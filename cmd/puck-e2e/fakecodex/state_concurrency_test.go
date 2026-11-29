package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

// startMutatingWriteLoop rewrites fake-state.json on every iteration, the way
// a busy fake Codex would, while leaving the shared recall intact so readers
// can check for torn files. A loadThread-only loop is not enough: skip-if-
// unchanged would leave the file untouched.
func startMutatingWriteLoop(t *testing.T, stop chan struct{}) (*sync.WaitGroup, *atomic.Int64) {
	t.Helper()
	var writes atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
				seq := n
				withState(func(state *world) {
					state.Envelope = fmt.Sprintf("write-%d", seq)
				})
				writes.Add(1)
			}
		}
	}()
	return &wg, &writes
}

func countPartialRecallReads(path string, read func(string) ([]byte, error), d time.Duration) (reads, partial int) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		body, err := read(path)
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
	return reads, partial
}

func requireMutatingWrites(t *testing.T, writes *atomic.Int64) {
	t.Helper()
	if got := writes.Load(); got < 2 {
		t.Fatalf("writer loop did not rewrite fake-state.json: writes=%d", got)
	}
}

// writeStateInPlace reproduces the pre-#109 truncate-then-write. A short pause
// after the truncate keeps the "atomic write disabled" case stably red, so the
// lock-free test is not a no-op.
func writeStateInPlace(path string, body []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		file.Close()
		return err
	}
	time.Sleep(time.Millisecond)
	_, err = file.Write(body)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// #109: a lock-free reader used to see a truncate-then-write of fake-state.json
// (6/1183 partial reads). Atomic rename plus skip-if-unchanged must keep even
// an unlocked ReadFile from observing a torn file while the writer is actually
// rewriting the file.
func TestFakeStateLockFreeReaderNeverSeesPartialFile(t *testing.T) {
	path := fixtureLargeFakeState(t)
	stop := make(chan struct{})
	wg, writes := startMutatingWriteLoop(t, stop)
	reads, partial := countPartialRecallReads(path, os.ReadFile, 3*time.Second)
	close(stop)
	wg.Wait()
	requireMutatingWrites(t, writes)
	if reads == 0 {
		t.Fatal("lock-free reader made no successful reads")
	}
	if partial > 0 {
		t.Fatalf("lock-free reader saw a partial fake state %d of %d times", partial, reads)
	}
}

// If atomic write is disabled, the same lock-free reader must still be able to
// observe a torn file. This keeps TestFakeStateLockFreeReaderNeverSeesPartialFile
// from going green as a no-op.
func TestFakeStateLockFreeReaderSeesPartialFileWithoutAtomicWrite(t *testing.T) {
	writeState = writeStateInPlace
	t.Cleanup(func() { writeState = writeStateAtomically })
	path := fixtureLargeFakeState(t)
	stop := make(chan struct{})
	wg, writes := startMutatingWriteLoop(t, stop)
	reads, partial := countPartialRecallReads(path, os.ReadFile, 3*time.Second)
	close(stop)
	wg.Wait()
	requireMutatingWrites(t, writes)
	if reads == 0 {
		t.Fatal("lock-free reader made no successful reads")
	}
	if partial == 0 {
		t.Fatalf("in-place writer produced no torn reads in %d lock-free attempts; the lock-free regression is not exercising a rewrite", reads)
	}
}

// #109: the harness (fakeRecall, fakeEnvelope) must take the same flock as the
// fake Codex writer, not just rely on atomic rename, and must stay clean while
// the writer is actually rewriting the file.
func TestFakeStateFlockedReaderNeverSeesPartialFile(t *testing.T) {
	path := fixtureLargeFakeState(t)
	stop := make(chan struct{})
	wg, writes := startMutatingWriteLoop(t, stop)
	reads, partial := countPartialRecallReads(path, fakestate.ReadFile, 3*time.Second)
	close(stop)
	wg.Wait()
	requireMutatingWrites(t, writes)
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
