package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWaitForPreflightResultIgnoresTransientThreadState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preflight.json")
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = os.WriteFile(path, []byte(`{"remotesLocal":true}`), 0o600)
	}()
	body, err := waitForPreflightResult(context.Background(), path, time.Second)
	if err != nil || string(body) != `{"remotesLocal":true}` {
		t.Fatalf("body=%q err=%v", body, err)
	}
}
