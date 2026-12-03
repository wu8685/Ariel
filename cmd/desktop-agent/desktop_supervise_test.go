package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wu8685/Ariel/internal/codex/appserver"
	"github.com/wu8685/Ariel/internal/probe"
)

func TestPlanEnablesUnlistedAlphaOnlyFromTheVerdict(t *testing.T) {
	view := desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "codex-new", IPCUp: true}
	kind, session, err := planDesktopSession(view, brainVerdict{Allowed: true}, sessionOptions{TasksEnabled: true})
	if err != nil || kind != planRun || !session.Brain || !session.IPCUp || session.Binary != "codex-new" {
		t.Fatalf("passing verdict kind=%v session=%+v err=%v", kind, session, err)
	}
	if !session.DisableExecutionSettings || !session.BlockTaskWrites {
		t.Fatalf("probe success relaxed P2 gates: %+v", session)
	}
	denied, deniedSession, err := planDesktopSession(view, brainVerdict{}, sessionOptions{TasksEnabled: true})
	if err != nil || denied != planRun || deniedSession.Brain {
		t.Fatalf("protocol denial still enabled brain: %+v %v", deniedSession, err)
	}
	idle, _, err := planDesktopSession(desktopObservation{Desktop: view.Desktop, CLI: view.CLI, Binary: view.Binary}, brainVerdict{}, sessionOptions{})
	if err != nil || idle != planIdle {
		t.Fatalf("brain off and IPC down did not wait: %v %v", idle, err)
	}
	if _, _, err := planDesktopSession(desktopObservation{Desktop: "1.2.3", CLI: "0.1.0", Binary: "codex", IPCUp: true}, brainVerdict{Allowed: true}, sessionOptions{}); err == nil {
		t.Fatal("unsupported pair was kept running")
	}
	hold, _, err := planDesktopSession(desktopObservation{Unavailable: true}, brainVerdict{Allowed: true}, sessionOptions{})
	if err != nil || hold != planHold {
		t.Fatalf("unreadable version did not hold: %v %v", hold, err)
	}
}

func TestDesktopDownThenUpReattachesWithoutLeavingTheSupervisor(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	view := desktopObservation{Desktop: "26.930.51102", CLI: "0.160.0", Binary: "codex-old", IPCUp: false}
	var runs []desktopSession
	probes := 0
	started := make(chan struct{}, 4)
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:   time.Hour,
		ProbeRetry: time.Hour,
		Now:        time.Now,
		Options:    sessionOptions{TasksEnabled: true},
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: admitCounting(&probes, nil),
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			runs = append(runs, session)
			mu.Unlock()
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			select {
			case <-started:
			case <-ctx.Done():
				return ctx.Err()
			}
			mu.Lock()
			defer mu.Unlock()
			if !view.IPCUp {
				view.IPCUp = true
				return nil
			}
			cancel()
			return ctx.Err()
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("supervisor exited on its own: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if probes != 0 || len(runs) != 2 || runs[0].IPCUp || !runs[0].Brain || !runs[1].IPCUp || !runs[1].Brain || runs[1].Binary != "codex-old" {
		t.Fatalf("reattach runs=%+v probes=%d", runs, probes)
	}
}

func TestVersionChangeReprobesAndReattachesInsideTheSameProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	view := desktopObservation{Desktop: "26.930.51102", CLI: "0.160.0", Binary: "codex-old", IPCUp: true}
	cache := &puckBrainProtocolFile{path: filepath.Join(t.TempDir(), "cache.json")}
	var runs []desktopSession
	probes := 0
	started := make(chan struct{}, 4)
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:   time.Hour,
		ProbeRetry: time.Hour,
		Now:        time.Now,
		Options:    sessionOptions{TasksEnabled: true},
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: admitCounting(&probes, cache),
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			runs = append(runs, session)
			mu.Unlock()
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			select {
			case <-started:
			case <-ctx.Done():
				return ctx.Err()
			}
			mu.Lock()
			defer mu.Unlock()
			if view.CLI == "0.160.0" {
				view = desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "codex-new", IPCUp: true}
				return nil
			}
			cancel()
			return ctx.Err()
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("supervisor exited on its own: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if probes != 1 || len(runs) != 2 || runs[0].CLI != "0.160.0" || !runs[0].Brain || runs[1].CLI != "0.171.0-alpha.13.2" || runs[1].Binary != "codex-new" || !runs[1].Brain {
		t.Fatalf("version change runs=%+v probes=%d", runs, probes)
	}
	if !runs[1].DisableExecutionSettings || !runs[1].BlockTaskWrites || cache.Rejected(runs[1].Desktop, runs[1].CLI) {
		t.Fatalf("new pair cached a success or relaxed gates: %+v", runs[1])
	}
}

func TestProtocolFailureIsCachedAndTimeoutRetriesLater(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cache := &puckBrainProtocolFile{path: filepath.Join(t.TempDir(), "cache.json")}
	var mu sync.Mutex
	view := desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "codex-new", IPCUp: true}
	now := time.Unix(1_000, 0)
	var runs []desktopSession
	var probeErr error = appserver.ErrPuckProbeProtocol
	probes := 0
	phase := 0
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:   time.Hour,
		ProbeRetry: 30 * time.Second,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		Options: sessionOptions{TasksEnabled: true},
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: func(ctx context.Context, view desktopObservation) brainVerdict {
			profile, profileErr := probe.CheckIPCProfile(view.Desktop, view.CLI)
			if profileErr != nil {
				t.Fatal(profileErr)
			}
			return verdictFromDecision(admitPuckBrain(ctx, profile, view.Desktop, view.CLI, view.Binary, cache, func(context.Context, string) error {
				mu.Lock()
				defer mu.Unlock()
				probes++
				return probeErr
			}, time.Second))
		},
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			runs = append(runs, session)
			mu.Unlock()
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			mu.Lock()
			defer mu.Unlock()
			phase++
			switch phase {
			case 1:
				if probes != 1 || cache.Rejected(view.Desktop, view.CLI) == false {
					t.Fatalf("protocol failure was not cached on the first pass: probes=%d", probes)
				}
				return nil
			case 2:
				if probes != 1 {
					t.Fatalf("cached protocol failure probed again: %d", probes)
				}
				view.CLI = "0.171.0-alpha.13.3"
				probeErr = context.DeadlineExceeded
				return nil
			case 3:
				if probes != 2 || cache.Rejected("26.1120.50957", "0.171.0-alpha.13.3") {
					t.Fatalf("timeout was cached or skipped: probes=%d", probes)
				}
				return nil
			case 4:
				if probes != 2 {
					t.Fatalf("timeout retried before the interval: %d", probes)
				}
				now = now.Add(31 * time.Second)
				probeErr = nil
				return nil
			default:
				if probes != 3 {
					t.Fatalf("successful retry did not run: probes=%d runs=%d", probes, len(runs))
				}
				cancel()
				return ctx.Err()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("supervisor exited on its own: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(runs) < 2 || runs[0].Brain || runs[len(runs)-1].CLI != "0.171.0-alpha.13.3" || !runs[len(runs)-1].Brain {
		t.Fatalf("runs=%+v probes=%d", runs, probes)
	}
}

func TestUnreadableDesktopWaitsUntilTheBundleAppears(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	view := desktopObservation{Unavailable: true}
	var runs []desktopSession
	started := make(chan struct{}, 2)
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:   time.Hour,
		ProbeRetry: time.Hour,
		Now:        time.Now,
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: admitCounting(new(int), nil),
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			runs = append(runs, session)
			mu.Unlock()
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			mu.Lock()
			waiting := view.Unavailable
			mu.Unlock()
			if waiting {
				mu.Lock()
				if len(runs) != 0 {
					mu.Unlock()
					t.Fatal("unreadable desktop started a session")
				}
				view = desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "codex-new", IPCUp: true}
				mu.Unlock()
				return nil
			}
			select {
			case <-started:
			case <-ctx.Done():
				return ctx.Err()
			}
			cancel()
			return ctx.Err()
		},
	})
	if !errors.Is(err, context.Canceled) || len(runs) != 1 || !runs[0].Brain || !runs[0].IPCUp {
		t.Fatalf("err=%v runs=%+v", err, runs)
	}
}

func TestDesktopObservationTreatsAMissingBundleAsUnavailable(t *testing.T) {
	missing := readDesktopObservation(context.Background(), "ChatGPT.app", "", "ipc.sock", desktopReaders{
		DesktopVersion: func(context.Context, string) (string, error) { return "", errors.New("missing") },
		Select: func(string, string) (string, string, error) {
			t.Fatal("binary was selected without a desktop version")
			return "", "", nil
		},
	})
	if !missing.Unavailable {
		t.Fatalf("missing bundle = %+v", missing)
	}
	binary := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := readDesktopObservation(context.Background(), "ChatGPT.app", "", "ipc.sock", desktopReaders{
		DesktopVersion: func(context.Context, string) (string, error) { return "26.1120.50957", nil },
		Select: func(explicit, bundled string) (string, string, error) {
			if explicit != "" || bundled == "" {
				t.Fatalf("select explicit=%s bundled=%s", explicit, bundled)
			}
			return binary, "0.171.0-alpha.13.2", nil
		},
		IPC: func(context.Context, string) bool { return false },
	})
	resolved, err := filepath.Abs(binary)
	if err != nil || got.Unavailable || got.IPCUp || got.Desktop != "26.1120.50957" || got.CLI != "0.171.0-alpha.13.2" || got.Binary != resolved {
		t.Fatalf("observation=%+v resolved=%s err=%v", got, resolved, err)
	}
}

func TestQAOneIPCBlip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ipc := []bool{true, true, false, true, true, true}
	var tick, starts int32
	err := superviseDesktop(ctx, supervisorConfig{
		Interval: time.Millisecond,
		Observe: func(context.Context) desktopObservation {
			i := atomic.AddInt32(&tick, 1) - 1
			if int(i) >= len(ipc) {
				cancel()
				return desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "/x/codex", IPCUp: true}
			}
			return desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "/x/codex", IPCUp: ipc[i]}
		},
		Admit: func(context.Context, desktopObservation) brainVerdict { return brainVerdict{Allowed: true} },
		Run: func(ctx context.Context, s desktopSession) error {
			atomic.AddInt32(&starts, 1)
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, d time.Duration) error { return ctx.Err() },
	})
	_ = err
	if starts != 1 {
		t.Fatalf("single IPC blip caused %d session starts", starts)
	}
}

func TestIPCDowngradeWaitsForConsecutiveMisses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seq := []bool{true}
	for i := 0; i < desktopIPCDownThreshold; i++ {
		seq = append(seq, false)
	}
	var tick, starts int32
	err := superviseDesktop(ctx, supervisorConfig{
		Interval: time.Millisecond,
		Observe: func(context.Context) desktopObservation {
			i := int(atomic.AddInt32(&tick, 1) - 1)
			up := false
			if i < len(seq) {
				up = seq[i]
			} else {
				cancel()
			}
			return desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "/x/codex", IPCUp: up}
		},
		Admit: func(context.Context, desktopObservation) brainVerdict { return brainVerdict{Allowed: true} },
		Run: func(ctx context.Context, s desktopSession) error {
			atomic.AddInt32(&starts, 1)
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	})
	if !errors.Is(err, context.Canceled) || starts != 2 {
		t.Fatalf("err=%v starts=%d observations=%d", err, starts, tick)
	}
}

func TestSessionSwitchWaitsForTheBrainTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	view := desktopObservation{Desktop: "26.930.51102", CLI: "0.160.0", Binary: "codex-old", IPCUp: true}
	busy := false
	var runs []string
	started := make(chan struct{}, 4)
	phase := 0
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:   time.Hour,
		ProbeRetry: time.Hour,
		Now:        time.Now,
		BrainBusy: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return busy
		},
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: func(ctx context.Context, view desktopObservation) brainVerdict {
			profile, profileErr := probe.CheckIPCProfile(view.Desktop, view.CLI)
			if profileErr != nil {
				t.Fatal(profileErr)
			}
			return verdictFromDecision(admitPuckBrain(ctx, profile, view.Desktop, view.CLI, view.Binary, nil, func(context.Context, string) error {
				return nil
			}, time.Second))
		},
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			runs = append(runs, session.Binary)
			mu.Unlock()
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			mu.Lock()
			step := phase
			phase++
			mu.Unlock()
			switch step {
			case 0:
				select {
				case <-started:
				case <-ctx.Done():
					return ctx.Err()
				}
				mu.Lock()
				busy = true
				view = desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "codex-new", IPCUp: true}
				mu.Unlock()
				return nil
			case 1:
				deadline := time.Now().Add(50 * time.Millisecond)
				for time.Now().Before(deadline) {
					mu.Lock()
					n := len(runs)
					mu.Unlock()
					if n != 1 {
						t.Fatalf("switched during a brain turn: %v", runs)
					}
					runtime.Gosched()
				}
				mu.Lock()
				busy = false
				mu.Unlock()
				return nil
			default:
				select {
				case <-started:
				case <-ctx.Done():
					return ctx.Err()
				}
				mu.Lock()
				defer mu.Unlock()
				if len(runs) != 2 || runs[1] != "codex-new" {
					t.Fatalf("turn end did not switch: %v", runs)
				}
				cancel()
				return ctx.Err()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("supervisor exited on its own: %v", err)
	}
}

func TestDesktopVersionRereadFollowsMtime(t *testing.T) {
	plist := time.Unix(10, 0)
	binary := time.Unix(20, 0)
	var versionReads, ipcReads int
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	readers := desktopReaders{
		DesktopVersion: func(context.Context, string) (string, error) {
			versionReads++
			return "26.1120.50957", nil
		},
		Select: func(string, string) (string, string, error) {
			versionReads++
			return bin, "0.171.0-alpha.13.2", nil
		},
		IPC: func(context.Context, string) bool {
			ipcReads++
			return true
		},
		Stat: func(path string) (time.Time, bool) {
			if strings.HasSuffix(path, "Info.plist") {
				return plist, true
			}
			return binary, true
		},
	}
	var cache desktopVersionCache
	first := readCachedDesktopObservation(context.Background(), "ChatGPT.app", "", "ipc.sock", readers, &cache)
	second := readCachedDesktopObservation(context.Background(), "ChatGPT.app", "", "ipc.sock", readers, &cache)
	if first.Unavailable || second.CLI != first.CLI || versionReads != 2 || ipcReads != 2 {
		t.Fatalf("unchanged mtime re-read versions: reads=%d ipc=%d first=%+v second=%+v", versionReads, ipcReads, first, second)
	}
	plist = plist.Add(time.Second)
	third := readCachedDesktopObservation(context.Background(), "ChatGPT.app", "", "ipc.sock", readers, &cache)
	if third.CLI != "0.171.0-alpha.13.2" || versionReads != 4 || ipcReads != 3 {
		t.Fatalf("plist mtime change did not re-read: reads=%d ipc=%d third=%+v", versionReads, ipcReads, third)
	}
	binary = binary.Add(time.Second)
	fourth := readCachedDesktopObservation(context.Background(), "ChatGPT.app", "", "ipc.sock", readers, &cache)
	if fourth.Binary == "" || versionReads != 6 {
		t.Fatalf("binary mtime change did not re-read: reads=%d fourth=%+v", versionReads, fourth)
	}
}

func TestBrainTurnWaitDefaultsToTenMinutes(t *testing.T) {
	if defaultBrainTurnWait != 10*time.Minute {
		t.Fatalf("default brain turn wait = %s", defaultBrainTurnWait)
	}
	now := time.Unix(1_700_000_000, 0)
	live := &liveSession{done: make(chan struct{})}
	var hold brainTurnHold
	cfg := supervisorConfig{BrainBusy: func() bool { return true }}
	if waiting, expired := hold.waiting(cfg, live, now); !waiting || expired {
		t.Fatalf("first observation waiting=%v expired=%v", waiting, expired)
	}
	if waiting, expired := hold.waiting(cfg, live, now.Add(defaultBrainTurnWait-time.Nanosecond)); !waiting || expired {
		t.Fatalf("inside the budget waiting=%v expired=%v", waiting, expired)
	}
	waiting, expired := hold.waiting(cfg, live, now.Add(defaultBrainTurnWait))
	if waiting || !expired {
		t.Fatalf("at the deadline waiting=%v expired=%v", waiting, expired)
	}
	cfg.BrainTurnWait = 15 * time.Millisecond
	hold = brainTurnHold{}
	if waiting, expired := hold.waiting(cfg, live, now); !waiting || expired {
		t.Fatalf("injected budget did not start waiting=%v expired=%v", waiting, expired)
	}
	if waiting, expired := hold.waiting(cfg, live, now.Add(15*time.Millisecond)); waiting || !expired {
		t.Fatalf("injected budget waiting=%v expired=%v", waiting, expired)
	}
}

func TestStuckBrainTurnSwitchesAfterTheWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	view := desktopObservation{Desktop: "26.930.51102", CLI: "0.160.0", Binary: "codex-old", IPCUp: true}
	busy := false
	var runs []string
	var logs []string
	started := make(chan struct{}, 4)
	phase := 0
	wait := 10 * time.Minute
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:      5 * time.Second,
		ProbeRetry:    time.Hour,
		BrainTurnWait: wait,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		Log: func(message string) {
			mu.Lock()
			logs = append(logs, message)
			mu.Unlock()
		},
		BrainBusy: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return busy
		},
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: func(context.Context, desktopObservation) brainVerdict { return brainVerdict{Allowed: true} },
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			runs = append(runs, session.Binary)
			mu.Unlock()
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			step := phase
			phase++
			mu.Unlock()
			switch step {
			case 0:
				select {
				case <-started:
				case <-ctx.Done():
					return ctx.Err()
				}
				mu.Lock()
				busy = true
				view = desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "codex-new", IPCUp: true}
				mu.Unlock()
				return nil
			case 1:
				if d >= wait {
					t.Fatalf("held for the whole budget in one sleep: %s", d)
				}
				mu.Lock()
				n := len(runs)
				mu.Unlock()
				if n != 1 {
					t.Fatalf("switched before the wait elapsed: %v", runs)
				}
				mu.Lock()
				now = now.Add(wait)
				mu.Unlock()
				return nil
			default:
				select {
				case <-started:
				case <-ctx.Done():
					t.Fatal("stuck brain turn did not switch after the wait")
				}
				mu.Lock()
				defer mu.Unlock()
				if len(runs) != 2 || runs[1] != "codex-new" || !strings.Contains(strings.Join(logs, "\n"), "warning:") {
					t.Fatalf("runs=%v logs=%v", runs, logs)
				}
				cancel()
				return ctx.Err()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("supervisor exited on its own: %v", err)
	}
}

func TestFinishedBrainTurnSwitchesWithoutWaitingOutTheBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	view := desktopObservation{Desktop: "26.930.51102", CLI: "0.160.0", Binary: "codex-old", IPCUp: true}
	busy := false
	var runs []string
	started := make(chan struct{}, 4)
	phase := 0
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:      5 * time.Second,
		ProbeRetry:    time.Hour,
		BrainTurnWait: 10 * time.Minute,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		BrainBusy: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return busy
		},
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: func(context.Context, desktopObservation) brainVerdict { return brainVerdict{Allowed: true} },
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			runs = append(runs, session.Binary)
			mu.Unlock()
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			if d >= 10*time.Minute {
				t.Fatalf("slept out the turn budget after the turn finished: %s", d)
			}
			mu.Lock()
			step := phase
			phase++
			mu.Unlock()
			switch step {
			case 0:
				select {
				case <-started:
				case <-ctx.Done():
					return ctx.Err()
				}
				mu.Lock()
				busy = true
				view = desktopObservation{Desktop: "26.1120.50957", CLI: "0.171.0-alpha.13.2", Binary: "codex-new", IPCUp: true}
				mu.Unlock()
				return nil
			case 1:
				mu.Lock()
				if len(runs) != 1 {
					mu.Unlock()
					t.Fatalf("switched while the turn was running: %v", runs)
				}
				busy = false
				mu.Unlock()
				return nil
			default:
				select {
				case <-started:
				case <-ctx.Done():
					t.Fatal("did not switch as soon as the brain turn finished")
				}
				cancel()
				return ctx.Err()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("supervisor exited on its own: %v", err)
	}
}

func TestStuckBrainTurnStillExitsOnUnsupportedVersion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var mu sync.Mutex
	now := time.Unix(1_700_000_000, 0)
	view := desktopObservation{Desktop: "26.930.51102", CLI: "0.160.0", Binary: "codex-old", IPCUp: true}
	busy := false
	var starts int
	var logs []string
	started := make(chan struct{}, 2)
	phase := 0
	wait := time.Minute
	err := superviseDesktop(ctx, supervisorConfig{
		Interval:      time.Hour,
		ProbeRetry:    time.Hour,
		BrainTurnWait: wait,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		Log: func(message string) {
			mu.Lock()
			logs = append(logs, message)
			mu.Unlock()
		},
		BrainBusy: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return busy
		},
		Observe: func(context.Context) desktopObservation {
			mu.Lock()
			defer mu.Unlock()
			return view
		},
		Admit: func(context.Context, desktopObservation) brainVerdict { return brainVerdict{Allowed: true} },
		Run: func(ctx context.Context, session desktopSession) error {
			mu.Lock()
			starts++
			mu.Unlock()
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		Sleep: func(ctx context.Context, _ time.Duration) error {
			mu.Lock()
			step := phase
			phase++
			mu.Unlock()
			switch step {
			case 0:
				select {
				case <-started:
				case <-ctx.Done():
					return ctx.Err()
				}
				mu.Lock()
				busy = true
				view = desktopObservation{Desktop: "1.2.3", CLI: "0.1.0", Binary: "codex-old", IPCUp: true}
				mu.Unlock()
				return nil
			case 1:
				mu.Lock()
				if starts != 1 {
					mu.Unlock()
					t.Fatalf("exited before the wait: starts=%d", starts)
				}
				now = now.Add(wait)
				mu.Unlock()
				return nil
			default:
				t.Fatal("unsupported version kept waiting after the brain turn budget")
			}
			return nil
		},
	})
	if err == nil || ctx.Err() != nil || !strings.Contains(strings.Join(logs, "\n"), "warning:") {
		t.Fatalf("err=%v ctx=%v logs=%v", err, ctx.Err(), logs)
	}
}

func TestSymlinkCodexBinaryRetargetRereadsVersion(t *testing.T) {
	dir := t.TempDir()
	firstFile := filepath.Join(dir, "first")
	secondFile := filepath.Join(dir, "second")
	link := filepath.Join(dir, "codex")
	stamp := time.Unix(1_700_000_000, 0)
	for _, path := range []string{firstFile, secondFile} {
		if err := os.WriteFile(path, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(firstFile, link); err != nil {
		t.Fatal(err)
	}
	var reads int
	readers := desktopReaders{
		DesktopVersion: func(context.Context, string) (string, error) { return "26.1120.50957", nil },
		Select: func(explicit, bundled string) (string, string, error) {
			reads++
			target, err := os.Readlink(explicit)
			if err != nil {
				t.Fatal(err)
			}
			if target == secondFile {
				return explicit, "0.171.0-alpha.13.3", nil
			}
			return explicit, "0.171.0-alpha.13.2", nil
		},
		IPC: func(context.Context, string) bool { return true },
		Stat: func(path string) (time.Time, bool) {
			if strings.HasSuffix(path, "Info.plist") {
				return time.Unix(10, 0), true
			}
			return fileModTime(path)
		},
		Link: fileLinkIdentity,
	}
	var cache desktopVersionCache
	first := readCachedDesktopObservation(context.Background(), "ChatGPT.app", link, "ipc.sock", readers, &cache)
	second := readCachedDesktopObservation(context.Background(), "ChatGPT.app", link, "ipc.sock", readers, &cache)
	if first.CLI != "0.171.0-alpha.13.2" || second.CLI != first.CLI || reads != 1 {
		t.Fatalf("stable symlink re-read versions: reads=%d first=%+v second=%+v", reads, first, second)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondFile, link); err != nil {
		t.Fatal(err)
	}
	third := readCachedDesktopObservation(context.Background(), "ChatGPT.app", link, "ipc.sock", readers, &cache)
	if third.CLI != "0.171.0-alpha.13.3" || reads != 2 {
		t.Fatalf("retargeted symlink did not re-read: reads=%d third=%+v", reads, third)
	}
}

func TestExplicitBinaryCacheKeyIncludesLinkTargetAndResolvedMtime(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	linkMod := time.Unix(30, 0)
	resolvedMod := time.Unix(40, 0)
	target := "first"
	var reads int
	readers := desktopReaders{
		DesktopVersion: func(context.Context, string) (string, error) { return "26.1120.50957", nil },
		Select: func(string, string) (string, string, error) {
			reads++
			if target == "second" {
				return bin, "0.171.0-alpha.13.3", nil
			}
			return bin, "0.171.0-alpha.13.2", nil
		},
		IPC: func(context.Context, string) bool { return true },
		Stat: func(path string) (time.Time, bool) {
			if strings.HasSuffix(path, "Info.plist") {
				return time.Unix(10, 0), true
			}
			return resolvedMod, true
		},
		Link: func(string) (time.Time, string, bool) { return linkMod, target, true },
	}
	var cache desktopVersionCache
	readCachedDesktopObservation(context.Background(), "ChatGPT.app", "codex-link", "ipc.sock", readers, &cache)
	readCachedDesktopObservation(context.Background(), "ChatGPT.app", "codex-link", "ipc.sock", readers, &cache)
	if reads != 1 {
		t.Fatalf("unchanged link re-read: %d", reads)
	}
	target = "second"
	changed := readCachedDesktopObservation(context.Background(), "ChatGPT.app", "codex-link", "ipc.sock", readers, &cache)
	if changed.CLI != "0.171.0-alpha.13.3" || reads != 2 {
		t.Fatalf("readlink target change did not re-read: reads=%d cli=%s", reads, changed.CLI)
	}
	target = "second"
	resolvedMod = resolvedMod.Add(time.Second)
	again := readCachedDesktopObservation(context.Background(), "ChatGPT.app", "codex-link", "ipc.sock", readers, &cache)
	if again.CLI == "" || reads != 3 {
		t.Fatalf("resolved mtime change did not re-read: reads=%d", reads)
	}
	linkMod = linkMod.Add(time.Second)
	readCachedDesktopObservation(context.Background(), "ChatGPT.app", "codex-link", "ipc.sock", readers, &cache)
	if reads != 4 {
		t.Fatalf("symlink mtime change did not re-read: reads=%d", reads)
	}
}

func admitCounting(probes *int, cache puckBrainProtocolCache) func(context.Context, desktopObservation) brainVerdict {
	return func(ctx context.Context, view desktopObservation) brainVerdict {
		profile, err := probe.CheckIPCProfile(view.Desktop, view.CLI)
		if err != nil {
			return brainVerdict{Log: puckBrainDeniedProfile}
		}
		return verdictFromDecision(admitPuckBrain(ctx, profile, view.Desktop, view.CLI, view.Binary, cache, func(context.Context, string) error {
			*probes++
			return nil
		}, time.Second))
	}
}
