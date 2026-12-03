package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wu8685/Ariel/internal/codex/appserver"
	"github.com/wu8685/Ariel/internal/probe"
)

const puckBrainProbeTimeout = 8 * time.Second

const (
	puckBrainDeniedProfile = "Puck brain disabled: this Codex/Desktop version has not passed the isolated Puck compatibility gate"
	puckBrainDeniedFresh   = "Puck brain disabled: isolated protocol probe rejected this Desktop/Codex pair"
	puckBrainDeniedCached  = "Puck brain disabled: this Desktop/Codex pair previously failed the isolated protocol probe"
	puckBrainDeniedTimeout = "Puck brain disabled for this process: isolated protocol probe timed out; the next Agent start will retry"
	puckBrainDeniedIPC     = "Puck brain disabled for this process: Desktop IPC was unavailable during the isolated protocol probe; the next Agent start will retry"
	puckBrainDeniedRetry   = "Puck brain disabled for this process: isolated protocol probe did not finish; the next Agent start will retry"
	puckBrainEnabledProbe  = "Puck brain enabled: isolated protocol probe accepted this Desktop/Codex pair"
)

type puckBrainProtocolCache interface {
	Rejected(desktop, cli string) bool
	Reject(desktop, cli string) error
}

type puckBrainDecision struct {
	Allowed bool
	Probed  bool
	Log     string
}

type puckBrainProber func(context.Context, string) error

func admitPuckBrain(ctx context.Context, profile probe.IPCProfileStatus, desktop, cli, binary string, cache puckBrainProtocolCache, probeFn puckBrainProber, timeout time.Duration) puckBrainDecision {
	desktop, cli = strings.TrimPrefix(desktop, "v"), strings.TrimPrefix(cli, "v")
	if profile == probe.IPCProfileVerified {
		return puckBrainDecision{Allowed: true}
	}
	if profile != probe.IPCProfileUnverified {
		return puckBrainDecision{Log: puckBrainDeniedProfile}
	}
	if _, ok := probedPuckBrainPairs[puckBrainVersionPair{desktop: desktop, cli: cli}]; ok {
		return puckBrainDecision{Allowed: true}
	}
	if cache != nil && cache.Rejected(desktop, cli) {
		return puckBrainDecision{Log: puckBrainDeniedCached}
	}
	if strings.TrimSpace(binary) == "" || probeFn == nil {
		return puckBrainDecision{Log: puckBrainDeniedRetry}
	}
	if timeout <= 0 {
		timeout = puckBrainProbeTimeout
	}
	log.Printf("Puck brain compatibility probe: Desktop %s / Codex %s", desktop, cli)
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		defer func() {
			if recover() != nil {
				errCh <- errors.New("isolated protocol probe failed")
			}
		}()
		errCh <- probeFn(probeCtx, binary)
	}()
	select {
	case err := <-errCh:
		return finishPuckBrainProbe(desktop, cli, cache, err, ctx.Err() != nil)
	case <-probeCtx.Done():
		select {
		case err := <-errCh:
			return finishPuckBrainProbe(desktop, cli, cache, err, ctx.Err() != nil)
		default:
		}
		if ctx.Err() != nil {
			return puckBrainDecision{Probed: true, Log: puckBrainDeniedRetry}
		}
		return puckBrainDecision{Probed: true, Log: puckBrainDeniedTimeout}
	}
}

func finishPuckBrainProbe(desktop, cli string, cache puckBrainProtocolCache, err error, parentCanceled bool) puckBrainDecision {
	if err == nil {
		return puckBrainDecision{Allowed: true, Probed: true, Log: puckBrainEnabledProbe}
	}
	if parentCanceled && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return puckBrainDecision{Probed: true, Log: puckBrainDeniedRetry}
	}
	switch {
	case errors.Is(err, appserver.ErrPuckProbeProtocol):
		if cache != nil {
			_ = cache.Reject(desktop, cli)
		}
		return puckBrainDecision{Probed: true, Log: puckBrainDeniedFresh}
	case errors.Is(err, appserver.ErrPuckProbeIPCUnavailable):
		return puckBrainDecision{Probed: true, Log: puckBrainDeniedIPC}
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return puckBrainDecision{Probed: true, Log: puckBrainDeniedTimeout}
	default:
		return puckBrainDecision{Probed: true, Log: puckBrainDeniedRetry}
	}
}

func applyPuckBrainGate(ctx context.Context, profile probe.IPCProfileStatus, desktop, cli, binary string) puckBrainDecision {
	return admitPuckBrain(ctx, profile, desktop, cli, binary, openPuckBrainProtocolCache(), appserver.ProbePuckBrainProtocol, puckBrainProbeTimeout)
}

type puckBrainPairRecord struct {
	Desktop string `json:"desktop"`
	CLI     string `json:"cli"`
}

type puckBrainProtocolFile struct{ path string }

func openPuckBrainProtocolCache() puckBrainProtocolCache {
	dir, err := os.UserCacheDir()
	if err != nil {
		return nil
	}
	path := filepath.Join(dir, "ariel", "puck-brain-protocol.json")
	if !puckBrainCachePathAllowed(path) {
		return nil
	}
	return &puckBrainProtocolFile{path: path}
}

func puckBrainCachePathAllowed(path string) bool {
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		codexHome = filepath.Join(home, ".codex")
	}
	cachePath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	codexPath, err := filepath.Abs(codexHome)
	if err != nil {
		return false
	}
	if cachePath == codexPath {
		return false
	}
	rel, err := filepath.Rel(codexPath, cachePath)
	return err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func (c *puckBrainProtocolFile) Rejected(desktop, cli string) bool {
	for _, pair := range c.load() {
		if pair.Desktop == desktop && pair.CLI == cli {
			return true
		}
	}
	return false
}

func (c *puckBrainProtocolFile) Reject(desktop, cli string) error {
	if desktop == "" || cli == "" || !puckBrainCachePathAllowed(c.path) {
		return errors.New("puck brain protocol cache refused")
	}
	pairs := c.load()
	for _, pair := range pairs {
		if pair.Desktop == desktop && pair.CLI == cli {
			return nil
		}
	}
	pairs = append(pairs, puckBrainPairRecord{Desktop: desktop, CLI: cli})
	if len(pairs) > 32 {
		pairs = pairs[len(pairs)-32:]
	}
	body, err := json.Marshal(struct {
		Rejected []puckBrainPairRecord `json:"rejected"`
	}{Rejected: pairs})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(c.path), "puck-brain-protocol-*.json")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tempName)
		}
	}()
	if _, err := temp.Write(body); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, c.path); err != nil {
		return err
	}
	ok = true
	return nil
}

func (c *puckBrainProtocolFile) load() []puckBrainPairRecord {
	body, err := os.ReadFile(c.path)
	if err != nil || len(body) == 0 || len(body) > 1<<16 {
		return nil
	}
	var doc struct {
		Rejected []puckBrainPairRecord `json:"rejected"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil
	}
	return doc.Rejected
}
