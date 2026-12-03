package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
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
