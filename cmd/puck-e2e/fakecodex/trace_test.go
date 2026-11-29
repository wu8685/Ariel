package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wu8685/Ariel/cmd/puck-e2e/tracelog"
)

func TestSlowStateLockIsTracedWithCaller(t *testing.T) {
	t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(t.TempDir(), "fake-state.json"))
	var buf bytes.Buffer
	restore := tracelog.SetOutput(&buf)
	defer restore()
	slowStateUser := func() {
		withState(func(state *world) { time.Sleep(stateTraceThreshold + 5*time.Millisecond) })
	}
	slowStateUser()
	withState(func(state *world) {}) // fast use stays silent
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("want one slow state-lock line, got %q", lines)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &event); err != nil {
		t.Fatal(err)
	}
	if event["event"] != "state-lock" || event["holdMs"].(float64) < float64(stateTraceThreshold.Milliseconds()) {
		t.Fatalf("event=%v", event)
	}
	if caller, _ := event["caller"].(string); caller == "" || caller == "withState" {
		t.Fatalf("caller=%v", event["caller"])
	}
}
