package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wu8685/Ariel/internal/codex/appserver"
	"github.com/wu8685/Ariel/internal/codex/desktopipc"
	"github.com/wu8685/Ariel/internal/probe"
)

func TestPuckBrainAllowlistStaysTheHistoricalPairs(t *testing.T) {
	if len(probedPuckBrainPairs) != 2 {
		t.Fatalf("allowlist changed shape: %#v", probedPuckBrainPairs)
	}
	for _, pair := range []puckBrainVersionPair{
		{desktop: "26.930.51102", cli: "0.160.0"},
		{desktop: "26.1103.60933", cli: "0.167.0-alpha.3.2"},
	} {
		if _, ok := probedPuckBrainPairs[pair]; !ok {
			t.Fatalf("historical pair missing: %#v", pair)
		}
	}
	for _, pair := range []puckBrainVersionPair{
		{desktop: "26.1120.50957", cli: "0.171.0-alpha.13.2"},
		{desktop: "26.1123.91003", cli: "0.171.0-alpha.13.2"},
		{desktop: "26.1120.50957", cli: "0.171.0-alpha.13.1"},
		{desktop: "26.1120.50957", cli: "0.171.0-alpha.13.3"},
		{desktop: "26.1103.60933", cli: "0.167.0-alpha.3.1"},
		{desktop: "26.1103.60934", cli: "0.167.0-alpha.3.2"},
	} {
		if _, ok := probedPuckBrainPairs[pair]; ok {
			t.Fatalf("pair was pinned instead of probed: %#v", pair)
		}
		if puckBrainAllowed(probe.IPCProfileUnverified, pair.desktop, pair.cli) {
			t.Fatalf("semver or neighbour pair skipped the probe: %#v", pair)
		}
	}
}

func TestPuckBrainStartupBudgetStaysShort(t *testing.T) {
	if puckBrainProbeTimeout != 8*time.Second {
		t.Fatalf("probe budget = %s, want 8s", puckBrainProbeTimeout)
	}
}

func TestPuckBrainAdmissionKeepsKnownPairsAndProbesTheProductionPair(t *testing.T) {
	profile, err := probe.CheckIPCProfile("26.1120.50957", "0.171.0-alpha.13.2")
	if err != nil || profile != probe.IPCProfileUnverified {
		t.Fatalf("production pair profile = %s %v", profile, err)
	}
	calls := 0
	blocking := func(context.Context, string) error {
		calls++
		return errors.New("probe should not run")
	}
	for _, tc := range []struct {
		profile      probe.IPCProfileStatus
		desktop, cli string
	}{
		{probe.IPCProfileVerified, "26.930.31730", "0.160.0"},
		{probe.IPCProfileUnverified, "26.930.51102", "0.160.0"},
		{probe.IPCProfileUnverified, "v26.930.51102", "v0.160.0"},
		{probe.IPCProfileUnverified, "26.1103.60933", "0.167.0-alpha.3.2"},
		{probe.IPCProfileUnverified, "v26.1103.60933", "v0.167.0-alpha.3.2"},
	} {
		decision := admitPuckBrain(context.Background(), tc.profile, tc.desktop, tc.cli, "codex", nil, blocking, time.Second)
		if !decision.Allowed || decision.Probed || decision.Log != "" {
			t.Fatalf("known pair was reprobed: %+v decision=%+v", tc, decision)
		}
	}
	if calls != 0 {
		t.Fatal("known pair invoked the startup probe")
	}
	denied := admitPuckBrain(context.Background(), probe.IPCProfileUnsupported, "26.1120.50957", "0.171.0-alpha.13.2", "codex", nil, blocking, time.Second)
	if denied.Allowed || denied.Probed || denied.Log != puckBrainDeniedProfile {
		t.Fatalf("unsupported profile = %+v", denied)
	}
	var probed string
	decision := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "v26.1120.50957", "v0.171.0-alpha.13.2", "codex", nil, func(_ context.Context, binary string) error {
		probed = binary
		return nil
	}, time.Second)
	if !decision.Allowed || !decision.Probed || probed != "codex" || decision.Log != puckBrainEnabledProbe {
		t.Fatalf("production pair decision=%+v probed=%s", decision, probed)
	}
}

func TestUnlistedAlphaPairEnablesBrainOnlyAfterAPassingProbe(t *testing.T) {
	cache := &puckBrainProtocolFile{path: filepath.Join(t.TempDir(), "ariel", "puck-brain-protocol.json")}
	calls := 0
	pass := func(context.Context, string) error {
		calls++
		return nil
	}
	enabled := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1120.50957", "0.171.0-alpha.13.2", "codex", cache, pass, time.Second)
	if !enabled.Allowed || !enabled.Probed || enabled.Log != puckBrainEnabledProbe || calls != 1 || cache.Rejected("26.1120.50957", "0.171.0-alpha.13.2") {
		t.Fatalf("passing probe did not enable the unlisted alpha: %+v calls=%d", enabled, calls)
	}
	reject := func(context.Context, string) error {
		calls++
		return appserver.ErrPuckProbeProtocol
	}
	disabled := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1120.50957", "0.171.0-alpha.13.1", "codex", cache, reject, time.Second)
	if disabled.Allowed || disabled.Log != puckBrainDeniedFresh || !cache.Rejected("26.1120.50957", "0.171.0-alpha.13.1") {
		t.Fatalf("protocol error did not disable and cache the alpha: %+v", disabled)
	}
	cached := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1120.50957", "0.171.0-alpha.13.1", "codex", cache, reject, time.Second)
	if cached.Allowed || cached.Probed || cached.Log != puckBrainDeniedCached || calls != 2 {
		t.Fatalf("cached protocol error reprobed: %+v calls=%d", cached, calls)
	}
	if cache.Rejected("26.1120.50957", "0.171.0-alpha.13.2") {
		t.Fatal("protocol cache spread to the passing alpha")
	}
}

func TestPuckBrainProtocolFailureIsCachedByExactPair(t *testing.T) {
	cache := &puckBrainProtocolFile{path: filepath.Join(t.TempDir(), "ariel", "puck-brain-protocol.json")}
	calls := 0
	reject := func(context.Context, string) error {
		calls++
		return appserver.ErrPuckProbeProtocol
	}
	first := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1120.50957", "0.171.0-alpha.13.2", "codex", cache, reject, time.Second)
	if first.Allowed || first.Log != puckBrainDeniedFresh || calls != 1 || !cache.Rejected("26.1120.50957", "0.171.0-alpha.13.2") {
		t.Fatalf("first decision=%+v calls=%d", first, calls)
	}
	body, err := os.ReadFile(cache.path)
	if err != nil || strings.Contains(string(body), "codex") || strings.Contains(string(body), "/") {
		t.Fatalf("cache leaked data: %s %v", body, err)
	}
	reloaded := &puckBrainProtocolFile{path: cache.path}
	second := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "v26.1120.50957", "v0.171.0-alpha.13.2", "codex", reloaded, reject, time.Second)
	if second.Allowed || second.Probed || second.Log != puckBrainDeniedCached || calls != 1 {
		t.Fatalf("cached decision=%+v calls=%d", second, calls)
	}
	neighbour := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1123.91003", "0.171.0-alpha.13.2", "codex", reloaded, func(context.Context, string) error {
		calls++
		return nil
	}, time.Second)
	if !neighbour.Allowed || calls != 2 {
		t.Fatalf("neighbouring build reused the cache: %+v calls=%d", neighbour, calls)
	}
	known := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.930.51102", "0.160.0", "codex", reloaded, reject, time.Second)
	if err := reloaded.Reject("26.930.51102", "0.160.0"); err != nil {
		t.Fatal(err)
	}
	known = admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.930.51102", "0.160.0", "codex", reloaded, reject, time.Second)
	if !known.Allowed || known.Probed || calls != 2 {
		t.Fatalf("allowlist lost to the cache: %+v calls=%d", known, calls)
	}
}

func TestPuckBrainIPCAndTimeoutStayRetryable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		log  string
	}{
		{"ipc", appserver.ErrPuckProbeIPCUnavailable, puckBrainDeniedIPC},
		{"timeout", context.DeadlineExceeded, puckBrainDeniedTimeout},
		{"closed", errors.New("codex app-server closed"), puckBrainDeniedRetry},
		{"no-rollout", errors.New("codex app-server request failed"), puckBrainDeniedRetry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &puckBrainProtocolFile{path: filepath.Join(t.TempDir(), "cache.json")}
			calls := 0
			probeFn := func(context.Context, string) error {
				calls++
				return tc.err
			}
			first := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1120.50957", "0.171.0-alpha.13.2", "codex", cache, probeFn, time.Second)
			second := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1120.50957", "0.171.0-alpha.13.2", "codex", cache, probeFn, time.Second)
			if first.Allowed || second.Allowed || first.Log != tc.log || calls != 2 || cache.Rejected("26.1120.50957", "0.171.0-alpha.13.2") {
				t.Fatalf("first=%+v second=%+v calls=%d", first, second, calls)
			}
			if _, err := os.Stat(cache.path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("retryable failure wrote a cache", err)
			}
		})
	}
}

func TestPuckBrainProbeTimeoutDoesNotBlockStartup(t *testing.T) {
	cache := &puckBrainProtocolFile{path: filepath.Join(t.TempDir(), "cache.json")}
	started := time.Now()
	decision := admitPuckBrain(context.Background(), probe.IPCProfileUnverified, "26.1120.50957", "0.171.0-alpha.13.2", "codex", cache, func(context.Context, string) error {
		<-make(chan struct{})
		return nil
	}, 40*time.Millisecond)
	if decision.Allowed || decision.Log != puckBrainDeniedTimeout || time.Since(started) > time.Second || cache.Rejected("26.1120.50957", "0.171.0-alpha.13.2") {
		t.Fatalf("decision=%+v elapsed=%s", decision, time.Since(started))
	}
}

func TestPuckBrainProtocolCacheRefusesCodexHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	cache := &puckBrainProtocolFile{path: filepath.Join(root, "puck-brain-protocol.json")}
	if err := cache.Reject("26.1120.50957", "0.171.0-alpha.13.2"); err == nil {
		t.Fatal("cache wrote inside CODEX_HOME")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("CODEX_HOME entries=%v err=%v", entries, err)
	}
	if !puckBrainCachePathAllowed(filepath.Join(t.TempDir(), "puck-brain-protocol.json")) {
		t.Fatal("cache outside CODEX_HOME was refused")
	}
}

func TestPassingProbeDoesNotRelaxSettingsOrTaskWrites(t *testing.T) {
	if desktopipc.SettingsProfileSupported("26.1120.50957", "0.171.0-alpha.13.2") {
		t.Fatal("unlisted alpha unlocked execution settings")
	}
	if !desktopipc.SettingsProfileSupported("26.930.51102", "0.160.0") {
		t.Fatal("historical settings pair was closed")
	}
	check := taskExecutionCheckForProfile(true, false, probe.IPCProfileUnverified)
	if check == nil || check(context.Background(), "", "/fixture") == nil {
		t.Fatal("startup probe removed the unverified task-write gate")
	}
}
