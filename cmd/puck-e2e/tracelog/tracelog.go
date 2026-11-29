// Package tracelog writes one JSON line per diagnostic event for the puck-e2e
// harness and its fake Codex processes (#109). It carries only timings,
// identifiers the harness already logs and short names, never prompt text.
package tracelog

import (
	"encoding/json"
	"io"
	"os"
	"sync"
	"time"
)

// FakeLogEnv names the file the fake Codex appends its trace to. The harness
// sets it inside the isolated directory; without it the fake writes stderr.
const FakeLogEnv = "PUCK_E2E_FAKE_LOG"

var (
	mu     sync.Mutex
	output io.Writer
	opened bool
)

func writer() io.Writer {
	if opened {
		return output
	}
	opened = true
	output = os.Stderr
	if path := os.Getenv(FakeLogEnv); path != "" {
		if file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			output = file
		}
	}
	return output
}

// SetOutput redirects the trace (tests); it returns a restore function.
func SetOutput(w io.Writer) func() {
	mu.Lock()
	previousOutput, previousOpened := output, opened
	output, opened = w, true
	mu.Unlock()
	return func() {
		mu.Lock()
		output, opened = previousOutput, previousOpened
		mu.Unlock()
	}
}

// Event writes {"time","msg","source","pid","event",fields...} as one line.
func Event(msg, source, event string, fields map[string]any) {
	line := map[string]any{"time": time.Now().Format(time.RFC3339Nano), "msg": msg, "source": source, "pid": os.Getpid(), "event": event}
	for key, value := range fields {
		if _, reserved := line[key]; !reserved {
			line[key] = value
		}
	}
	body, err := json.Marshal(line)
	if err != nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	_, _ = writer().Write(append(body, '\n'))
}

// Step logs a start line now and returns a func that logs the matching end
// line with durationMs; use it for every blocking harness step.
func Step(source, step string, fields map[string]any) func(ok bool, extra map[string]any) {
	started := time.Now()
	start := map[string]any{"step": step, "phase": "start"}
	for key, value := range fields {
		start[key] = value
	}
	Event("harness-step", source, "step", start)
	return func(ok bool, extra map[string]any) {
		end := map[string]any{"step": step, "phase": "end", "ok": ok, "durationMs": time.Since(started).Milliseconds()}
		for key, value := range fields {
			end[key] = value
		}
		for key, value := range extra {
			end[key] = value
		}
		Event("harness-step", source, "step", end)
	}
}
