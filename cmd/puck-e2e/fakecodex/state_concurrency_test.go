package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wu8685/Ariel/cmd/puck-e2e/fakestate"
)

func fixtureLargeFakeState(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-state.json")
	t.Setenv("PUCK_E2E_FAKE_STATE", path)
	turns := make([]storedTurn, 0, 400)
	for i := 0; i < 400; i++ {
		turns = append(turns, storedTurn{ID: fmt.Sprintf("turn-%d", i), Status: json.RawMessage(`"completed"`), Items: []json.RawMessage{json.RawMessage(`{"type":"agentMessage","text":"` + strings.Repeat("x", 1800) + `"}`)}})
	}
	saveThread(storedThread{ID: "big", Turns: turns})
	rememberRecall("shared", map[string]any{"data": map[string]any{"memories": []any{map[string]any{"text": "FIXTURE_SHARED_FACT"}}}})
	if info, err := os.Stat(path); err != nil || info.Size() < 600<<10 {
		t.Fatalf("fixture state too small: %v %v", info, err)
	}
	return path
}

func startLoadLoop(t *testing.T, stop chan struct{}) *sync.WaitGroup {
	t.Helper()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = loadThread("big") // a pure read, as the Agent's thread/read polling does
			}
		}
	}()
	return &wg
}

// #109: a lock-free reader used to see a truncate-then-write of fake-state.json
// (6/1183 partial reads). Atomic rename plus skip-if-unchanged must keep even
// an unlocked ReadFile from observing a torn file.
func TestFakeStateLockFreeReaderNeverSeesPartialFile(t *testing.T) {
	path := fixtureLargeFakeState(t)
	stop := make(chan struct{})
	wg := startLoadLoop(t, stop)
	deadline := time.Now().Add(3 * time.Second)
	reads, partial := 0, 0
	for time.Now().Before(deadline) {
		body, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		reads++
		var state struct {
			Recalls map[string]string `json:"recalls"`
		}
		if json.Unmarshal(body, &state) != nil || state.Recalls["shared"] == "" {
			partial++
		}
	}
	close(stop)
	wg.Wait()
	if partial > 0 {
		t.Fatalf("lock-free reader saw a partial fake state %d of %d times", partial, reads)
	}
}

// #109: the harness (fakeRecall, fakeEnvelope) must take the same flock as the
// fake Codex writer, not just rely on atomic rename.
func TestFakeStateFlockedReaderNeverSeesPartialFile(t *testing.T) {
	path := fixtureLargeFakeState(t)
	stop := make(chan struct{})
	wg := startLoadLoop(t, stop)
	deadline := time.Now().Add(3 * time.Second)
	reads, partial := 0, 0
	for time.Now().Before(deadline) {
		body, err := fakestate.ReadFile(path)
		if err != nil {
			continue
		}
		reads++
		var state struct {
			Recalls map[string]string `json:"recalls"`
		}
		if json.Unmarshal(body, &state) != nil || state.Recalls["shared"] == "" {
			partial++
		}
	}
	close(stop)
	wg.Wait()
	if reads == 0 {
		t.Fatal("flocked reader made no successful reads")
	}
	if partial > 0 {
		t.Fatalf("flocked reader saw a partial fake state %d of %d times", partial, reads)
	}
}

func TestFakeStateFlockedReaderWaitsForWithState(t *testing.T) {
	path := fixtureLargeFakeState(t)
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		withState(func(state *world) {
			close(started)
			time.Sleep(250 * time.Millisecond)
			if state.Recalls == nil {
				state.Recalls = map[string]string{}
			}
			state.Recalls["shared"] = `{"data":{"memories":[{"text":"UPDATED_SHARED_FACT"}]}}`
		})
		close(done)
	}()
	<-started
	start := time.Now()
	body, err := fakestate.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("harness read did not wait for the writer flock: %s", elapsed)
	}
	<-done
	if !strings.Contains(string(body), "UPDATED_SHARED_FACT") {
		t.Fatalf("flocked reader did not see the writer's completed state")
	}
}
