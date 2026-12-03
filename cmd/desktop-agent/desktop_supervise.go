package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wu8685/Ariel/internal/codex/desktopipc"
	"github.com/wu8685/Ariel/internal/probe"
)

const (
	desktopObserveInterval  = 5 * time.Second
	desktopProbeRetry       = 30 * time.Second
	desktopIPCDownThreshold = 3
)

type desktopObservation struct {
	Desktop, CLI, Binary string
	IPCUp                bool
	Unavailable          bool
}

type brainVerdict struct {
	Allowed bool
	Retry   bool
	Log     string
}

func verdictFromDecision(decision puckBrainDecision) brainVerdict {
	return brainVerdict{
		Allowed: decision.Allowed,
		Retry:   !decision.Allowed && (decision.Log == puckBrainDeniedTimeout || decision.Log == puckBrainDeniedIPC || decision.Log == puckBrainDeniedRetry),
		Log:     decision.Log,
	}
}

type desktopSession struct {
	Desktop, CLI, Binary     string
	IPCUp                    bool
	Brain                    bool
	DisableExecutionSettings bool
	BlockTaskWrites          bool
}

type sessionPlanKind int

const (
	planHold sessionPlanKind = iota
	planIdle
	planRun
)

type sessionOptions struct {
	TasksEnabled, TasksManagerOnly, ForceDisableSettings bool
}

type desktopReaders struct {
	DesktopVersion func(context.Context, string) (string, error)
	Select         func(explicit, bundled string) (string, string, error)
	IPC            func(context.Context, string) bool
	Stat           func(string) (time.Time, bool)
}

type desktopVersionCache struct {
	valid              bool
	plist, binaryMod   time.Time
	desktop, cli, path string
}

type supervisorConfig struct {
	Interval, ProbeRetry time.Duration
	Options              sessionOptions
	Observe              func(context.Context) desktopObservation
	Admit                func(context.Context, desktopObservation) brainVerdict
	Run                  func(context.Context, desktopSession) error
	Sleep                func(context.Context, time.Duration) error
	Now                  func() time.Time
	Log                  func(string)
	BrainBusy            func() bool
}

type ipcState struct {
	known  bool
	up     bool
	misses int
}

func (s *ipcState) effective(raw bool) bool {
	if !s.known {
		s.known = true
		s.up = raw
		return raw
	}
	if raw {
		s.up = true
		s.misses = 0
		return true
	}
	if !s.up {
		return false
	}
	s.misses++
	if s.misses >= desktopIPCDownThreshold {
		s.up = false
		s.misses = 0
		return false
	}
	return true
}

type liveSession struct {
	session desktopSession
	cancel  context.CancelFunc
	done    chan struct{}
}

func (l *liveSession) finished() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

func observationReady(view desktopObservation) bool {
	return !view.Unavailable && strings.TrimSpace(view.Desktop) != "" && strings.TrimSpace(view.CLI) != "" && strings.TrimSpace(view.Binary) != ""
}

func planDesktopSession(view desktopObservation, verdict brainVerdict, opt sessionOptions) (sessionPlanKind, desktopSession, error) {
	if !observationReady(view) {
		return planHold, desktopSession{}, nil
	}
	profile, err := probe.CheckIPCProfile(view.Desktop, view.CLI)
	if err != nil {
		return planIdle, desktopSession{}, err
	}
	session := desktopSession{
		Desktop:                  strings.TrimPrefix(view.Desktop, "v"),
		CLI:                      strings.TrimPrefix(view.CLI, "v"),
		Binary:                   view.Binary,
		IPCUp:                    view.IPCUp,
		Brain:                    verdict.Allowed,
		DisableExecutionSettings: opt.ForceDisableSettings || !desktopipc.SettingsProfileSupported(view.Desktop, view.CLI),
		BlockTaskWrites:          taskExecutionCheckForProfile(opt.TasksEnabled, opt.TasksManagerOnly, profile) != nil,
	}
	if !session.IPCUp && !session.Brain {
		return planIdle, session, nil
	}
	return planRun, session, nil
}

func readDesktopObservation(ctx context.Context, app, explicit, socket string, readers desktopReaders) desktopObservation {
	if readers.DesktopVersion == nil || readers.Select == nil {
		return desktopObservation{Unavailable: true}
	}
	desktop, err := readers.DesktopVersion(ctx, app)
	if err != nil || strings.TrimSpace(desktop) == "" {
		return desktopObservation{Unavailable: true}
	}
	selected, cli, err := readers.Select(explicit, probe.BundledBinary(app))
	if err != nil || strings.TrimSpace(selected) == "" || strings.TrimSpace(cli) == "" {
		return desktopObservation{Unavailable: true}
	}
	resolved, err := filepath.EvalSymlinks(selected)
	if err != nil {
		return desktopObservation{Unavailable: true}
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return desktopObservation{Unavailable: true}
	}
	ipc := false
	if readers.IPC != nil {
		ipc = readers.IPC(ctx, socket)
	}
	return desktopObservation{Desktop: desktop, CLI: cli, Binary: resolved, IPCUp: ipc}
}

type installedDesktopReader struct {
	cache desktopVersionCache
}

func (r *installedDesktopReader) Observe(ctx context.Context, app, explicit, socket string) desktopObservation {
	return readCachedDesktopObservation(ctx, app, explicit, socket, desktopReaders{
		DesktopVersion: probe.DesktopVersion,
		Select: func(explicit, bundled string) (string, string, error) {
			return probe.SelectBinary(explicit, bundled, func(path string) (string, error) {
				return probe.BinaryVersion(ctx, path)
			})
		},
		IPC:  desktopIPCReady,
		Stat: fileModTime,
	}, &r.cache)
}

func fileModTime(path string) (time.Time, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

func readCachedDesktopObservation(ctx context.Context, app, explicit, socket string, readers desktopReaders, cache *desktopVersionCache) desktopObservation {
	if readers.Stat == nil || cache == nil {
		return readDesktopObservation(ctx, app, explicit, socket, readers)
	}
	plistMod, plistOK := readers.Stat(filepath.Join(app, "Contents", "Info.plist"))
	candidate := explicit
	if cache.valid {
		candidate = cache.path
	} else if candidate == "" {
		candidate = probe.BundledBinary(app)
	}
	binaryMod, binaryOK := readers.Stat(candidate)
	if cache.valid && plistOK && binaryOK && cache.plist.Equal(plistMod) && cache.binaryMod.Equal(binaryMod) {
		ipc := false
		if readers.IPC != nil {
			ipc = readers.IPC(ctx, socket)
		}
		return desktopObservation{Desktop: cache.desktop, CLI: cache.cli, Binary: cache.path, IPCUp: ipc}
	}
	obs := readDesktopObservation(ctx, app, explicit, socket, readers)
	if obs.Unavailable {
		return obs
	}
	resolvedMod, resolvedOK := readers.Stat(obs.Binary)
	cache.plist = plistMod
	cache.binaryMod = resolvedMod
	cache.desktop = obs.Desktop
	cache.cli = obs.CLI
	cache.path = obs.Binary
	cache.valid = plistOK && resolvedOK
	return obs
}

func desktopIPCReady(ctx context.Context, socket string) bool {
	if strings.TrimSpace(socket) == "" {
		return false
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client, err := probe.Connect(checkCtx, socket)
	if err != nil {
		return false
	}
	client.Close()
	return true
}

func admitDesktopBrain(ctx context.Context, enabled bool, view desktopObservation, cache puckBrainProtocolCache, probeFn puckBrainProber) brainVerdict {
	profile, err := probe.CheckIPCProfile(view.Desktop, view.CLI)
	if err != nil {
		return brainVerdict{Log: puckBrainDeniedProfile}
	}
	if profile == probe.IPCProfileUnverified {
		log.Printf("compatibility warning: Desktop %s / Codex %s is above the minimum profile and has not been verified version-by-version; incompatible IPC operations will fail", strings.TrimPrefix(view.Desktop, "v"), strings.TrimPrefix(view.CLI, "v"))
	}
	if !enabled {
		return brainVerdict{}
	}
	return verdictFromDecision(admitPuckBrain(ctx, profile, view.Desktop, view.CLI, view.Binary, cache, probeFn, puckBrainProbeTimeout))
}

func superviseDesktop(ctx context.Context, cfg supervisorConfig) error {
	if cfg.Interval <= 0 {
		cfg.Interval = desktopObserveInterval
	}
	if cfg.ProbeRetry <= 0 {
		cfg.ProbeRetry = desktopProbeRetry
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepContext
	}
	if cfg.Log == nil {
		cfg.Log = func(message string) {
			if message != "" {
				log.Print(message)
			}
		}
	}
	var live *liveSession
	stop := func() {
		if live == nil {
			return
		}
		live.cancel()
		<-live.done
		live = nil
	}
	defer stop()
	backoff := newReconnectBackoff()
	var haveVerdict bool
	var lastPair string
	var verdict brainVerdict
	var nextProbe time.Time
	var lastLog string
	var ipc ipcState
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		view := cfg.Observe(ctx)
		if observationReady(view) {
			view.IPCUp = ipc.effective(view.IPCUp)
			pair := strings.TrimPrefix(view.Desktop, "v") + "\x00" + strings.TrimPrefix(view.CLI, "v")
			now := cfg.Now()
			if !haveVerdict || pair != lastPair || (verdict.Retry && !now.Before(nextProbe)) {
				verdict = cfg.Admit(ctx, view)
				haveVerdict = true
				lastPair = pair
				if verdict.Retry {
					nextProbe = now.Add(cfg.ProbeRetry)
				}
				if verdict.Log != "" && verdict.Log != lastLog {
					cfg.Log(verdict.Log)
					lastLog = verdict.Log
				}
			}
		}
		kind, next, fatal := planDesktopSession(view, verdict, cfg.Options)
		if fatal != nil {
			if holdForBrainTurn(cfg, live) {
				if err := cfg.Sleep(ctx, cfg.Interval); err != nil {
					return err
				}
				continue
			}
			return fatal
		}
		switch kind {
		case planIdle:
			if holdForBrainTurn(cfg, live) {
				break
			}
			stop()
		case planHold:
			if live != nil && live.finished() {
				session := live.session
				live = nil
				if err := cfg.Sleep(ctx, backoff.nextDelay(0.5)); err != nil {
					return err
				}
				live = startDesktopSession(ctx, cfg, session)
			}
		case planRun:
			if live != nil && !live.finished() && live.session == next {
				break
			}
			if holdForBrainTurn(cfg, live) {
				break
			}
			restartSame := live != nil && live.finished() && live.session == next
			stop()
			if restartSame {
				if err := cfg.Sleep(ctx, backoff.nextDelay(0.5)); err != nil {
					return err
				}
			} else {
				backoff.connected()
			}
			live = startDesktopSession(ctx, cfg, next)
		}
		if err := cfg.Sleep(ctx, cfg.Interval); err != nil {
			return err
		}
	}
}

func holdForBrainTurn(cfg supervisorConfig, live *liveSession) bool {
	if live == nil || live.finished() || cfg.BrainBusy == nil {
		return false
	}
	return cfg.BrainBusy()
}

func startDesktopSession(ctx context.Context, cfg supervisorConfig, session desktopSession) *liveSession {
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if cfg.Run != nil {
			_ = cfg.Run(runCtx, session)
		}
	}()
	return &liveSession{session: session, cancel: cancel, done: done}
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if delay < 0 {
		delay = 0
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
