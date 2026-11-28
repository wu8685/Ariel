package desktopagent

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/wu8685/Ariel/internal/codex/appserver"
)

type recordingExecutionProcess struct {
	mu        sync.Mutex
	calls     map[string]map[string]any
	done      chan struct{}
	closeOnce sync.Once
}

func newRecordingExecutionProcess() *recordingExecutionProcess {
	return &recordingExecutionProcess{calls: map[string]map[string]any{}, done: make(chan struct{})}
}

func (p *recordingExecutionProcess) Call(_ context.Context, method string, params any, result any) error {
	encoded, _ := json.Marshal(params)
	var values map[string]any
	_ = json.Unmarshal(encoded, &values)
	p.mu.Lock()
	p.calls[method] = values
	p.mu.Unlock()
	switch method {
	case "thread/start":
		return errors.New("stop after recording thread parameters")
	case "turn/start":
		return json.Unmarshal([]byte(`{"turn":{"id":"turn-fixture"}}`), result)
	}
	return nil
}

func (p *recordingExecutionProcess) Incoming() <-chan brainFrame { return nil }
func (p *recordingExecutionProcess) Reply(context.Context, json.RawMessage, any, any) error {
	return nil
}
func (p *recordingExecutionProcess) Done() <-chan struct{} { return p.done }
func (p *recordingExecutionProcess) Err() error            { return nil }
func (p *recordingExecutionProcess) Close() error {
	p.closeOnce.Do(func() { close(p.done) })
	return nil
}

func TestPuckExecutionShellEnvironmentDefaultsToUnchanged(t *testing.T) {
	process := newRecordingExecutionProcess()
	live := newHeadlessLive("/fixture/codex", "thread-fixture", t.TempDir())
	live.startInteractive = func(context.Context, string, string) (executionProcess, error) {
		return process, nil
	}
	defer live.Close()
	if _, err := live.StartWithExecutionPolicy(context.Background(), "message-fixture", "fixture", nil, "full"); err != nil {
		t.Fatal(err)
	}
	if _, exists := process.calls["turn/start"]["config"]; exists {
		t.Fatal("default execution thread unexpectedly overrides the Codex environment")
	}
}
