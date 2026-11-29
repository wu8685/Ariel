package desktopagent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/wu8685/Ariel/internal/codex/appserver"
)

func TestAppServerBootstrapCanonicalizesSymlinkedWorkspace(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "workspace-alias")
	if err := os.Symlink(workspace, alias); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	process := newRecordingExecutionProcess()
	process.done = make(chan struct{})
	bootstrapper := AppServerBootstrapper{Binary: "/fixture/codex"}
	bootstrapper.startInteractive = func(_ context.Context, _ string, cwd string) (executionProcess, error) {
		if cwd != canonical {
			t.Errorf("process cwd is not canonical")
		}
		return process, nil
	}
	_, err = bootstrapper.Bootstrap(context.Background(), alias, "message-fixture", "fixture", nil)
	if !errors.Is(err, appserver.ErrOutcomeUnknown) {
		t.Fatalf("bootstrap error = %v", err)
	}
	if got := process.calls["thread/start"]["cwd"]; got != canonical {
		t.Fatalf("thread/start cwd is not canonical: %v", got)
	}
}
