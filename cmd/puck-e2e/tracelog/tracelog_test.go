package tracelog

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStepWritesStartAndEndWithDuration(t *testing.T) {
	var buf bytes.Buffer
	restore := SetOutput(&buf)
	defer restore()
	done := Step("harness", "rpc:puck.group.message.send", map[string]any{"scenario": "0152-P2-ExpiryTimer"})
	time.Sleep(5 * time.Millisecond)
	done(false, map[string]any{"error": "timeout"})
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines=%q", lines)
	}
	var start, end map[string]any
	if json.Unmarshal([]byte(lines[0]), &start) != nil || json.Unmarshal([]byte(lines[1]), &end) != nil {
		t.Fatalf("not json: %q", lines)
	}
	if start["phase"] != "start" || end["phase"] != "end" || end["ok"] != false || end["error"] != "timeout" || end["scenario"] != "0152-P2-ExpiryTimer" {
		t.Fatalf("start=%v end=%v", start, end)
	}
	if duration, _ := end["durationMs"].(float64); duration < 5 {
		t.Fatalf("durationMs=%v", end["durationMs"])
	}
	if _, err := time.Parse(time.RFC3339Nano, start["time"].(string)); err != nil {
		t.Fatalf("time=%v", start["time"])
	}
}

func TestEventFileFromEnv(t *testing.T) {
	path := t.TempDir() + "/fake.log"
	t.Setenv(FakeLogEnv, path)
	mu.Lock()
	previousOutput, previousOpened := output, opened
	output, opened = nil, false
	mu.Unlock()
	defer func() { mu.Lock(); output, opened = previousOutput, previousOpened; mu.Unlock() }()
	Event("fake-codex", "brain", "tool-result", map[string]any{"waitMs": 3, "event": "spoofed"})
	body, err := readFile(path)
	if err != nil || !strings.Contains(body, `"event":"tool-result"`) || !strings.Contains(body, `"waitMs":3`) {
		t.Fatalf("body=%q err=%v", body, err)
	}
}
