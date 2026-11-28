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

func TestPuckExecutionShellEnvironmentScopedToHeadlessThreads(t *testing.T) {
	path := "/isolated/tool-bin:/usr/bin:/bin"
	process := newRecordingExecutionProcess()
	bootstrapper := AppServerBootstrapper{
		Binary:             "/fixture/codex",
		ExecutionShellPath: path,
		startInteractive: func(context.Context, string, string) (executionProcess, error) {
			return process, nil
		},
	}
	_, err := bootstrapper.BootstrapWithExecutionPolicy(context.Background(), t.TempDir(), "00000000-0000-4000-8000-000000000076", "fixture", nil, nil, "full")
	if !errors.Is(err, appserver.ErrOutcomeUnknown) {
		t.Fatalf("bootstrap error=%v", err)
	}
	assertExecutionShellEnvironment(t, process.calls["thread/start"], path)

	live := newHeadlessLive("/fixture/codex", "thread-fixture", t.TempDir())
	live.executionShellPath = path
	live.startInteractive = func(context.Context, string, string) (executionProcess, error) {
		return process, nil
	}
	defer live.Close()
	if _, err := live.StartWithExecutionPolicy(context.Background(), "message-fixture", "fixture", nil, "full"); err != nil {
		t.Fatal(err)
	}
	assertExecutionShellEnvironment(t, process.calls["turn/start"], path)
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

func TestPuckExecutionShellEnvironmentPreservesModelConfig(t *testing.T) {
	params := map[string]any{"config": map[string]any{"model_reasoning_effort": "high"}}
	addExecutionShellEnvironment(params, "/fixture/tool-bin:/usr/bin:/bin")
	config := params["config"].(map[string]any)
	if config["model_reasoning_effort"] != "high" {
		t.Fatal("shell environment overwrote execution settings")
	}
	assertExecutionShellEnvironment(t, params, "/fixture/tool-bin:/usr/bin:/bin")
}

func assertExecutionShellEnvironment(t *testing.T, params map[string]any, path string) {
	t.Helper()
	config, _ := params["config"].(map[string]any)
	policy, _ := config["shell_environment_policy"].(map[string]any)
	set, _ := policy["set"].(map[string]any)
	if policy["inherit"] != "all" || set["PATH"] != path || set["GH_TOKEN"] != "" || set["GITHUB_TOKEN"] != "" {
		t.Fatalf("shell environment policy=%#v", policy)
	}
}
