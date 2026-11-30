package puck

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wu8685/Ariel/internal/relay"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) events(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("bad trace line %q: %v", line, err)
		}
		out = append(out, entry)
	}
	return out
}

func captureWakeTrace(t *testing.T) *syncBuffer {
	t.Helper()
	buffer := &syncBuffer{}
	previous := wakeTraceLogger.Load()
	wakeTraceLogger.Store(slog.New(slog.NewJSONHandler(buffer, nil)))
	t.Cleanup(func() { wakeTraceLogger.Store(previous) })
	return buffer
}

func TestGroupMessageLogsWakeLockAndMemberPumps(t *testing.T) {
	trace := captureWakeTrace(t)
	module, bridge, group := groupFixture(t)
	bridge.turnIDs = []string{"turn-lauren"}
	sendGroupFixture(t, module, group.ID, "trace-mention", "@Lauren 看一下")

	var lock, start, end map[string]any
	for _, entry := range trace.events(t) {
		if entry["source"] != "group-message" {
			continue
		}
		switch entry["event"] {
		case "wake-lock":
			lock = entry
		case "wake-member-start":
			start = entry
		case "wake-member-end":
			end = entry
		}
	}
	if lock == nil || start == nil || end == nil {
		t.Fatalf("missing group-message wake trace: lock=%v start=%v end=%v", lock, start, end)
	}
	for _, key := range []string{"waitMs", "holdMs"} {
		if _, ok := lock[key].(float64); !ok {
			t.Fatalf("wake-lock missing %s: %v", key, lock)
		}
	}
	if lock["members"] != float64(1) {
		t.Fatalf("wake-lock members = %v, want 1", lock["members"])
	}
	digest := wakeMemberDigest("bot-lauren")
	if start["member"] != digest || end["member"] != digest || strings.Contains(digest, "bot-lauren") {
		t.Fatalf("member digest mismatch: start=%v end=%v", start, end)
	}
	if end["result"] != "turn-started" {
		t.Fatalf("member result = %v, want turn-started", end["result"])
	}
	if _, ok := end["durationMs"].(float64); !ok {
		t.Fatalf("wake-member-end missing durationMs: %v", end)
	}
}

// #109: a member's in-flight post_group tool call and a concurrent group
// message whose member turn.start RPC is slow must not wait on each other.
// The slow RPC is gated by a channel, not a sleep, and released once the tool
// call has been dispatched; both sides must then finish within a short bound.
func TestGroupMessageAndMemberToolCallDoNotMutuallyWait(t *testing.T) {
	trace := captureWakeTrace(t)
	module, bridge, group := groupFixture(t)
	bridge.turnIDs = []string{"turn-lauren", "turn-qa"}
	ctx := context.Background()
	sendGroupFixture(t, module, group.ID, "first-mention", "@Lauren 先做")
	if module.pendingTurn("bot-lauren").turnID != "turn-lauren" {
		t.Fatal("Lauren turn did not start")
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	toolResult := make(chan struct{}, 4)
	var once sync.Once
	bridge.mu.Lock()
	bridge.beforeForward = func(method string) {
		switch method {
		case "puck.brain.turn.start":
			once.Do(func() { close(entered) })
			<-release
		case "puck.brain.toolResult":
			toolResult <- struct{}{}
		}
	}
	bridge.mu.Unlock()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	sendDone := make(chan relay.PuckResponse, 1)
	go func() {
		sendDone <- module.Handle(ctx, "puck.group.message.send", mustJSON(map[string]any{
			"groupId": group.ID, "clientMessageId": "second-mention", "text": "@QA 请复核",
		}))
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("group message never reached the member turn.start RPC")
	}

	if module.wakeMu.TryLock() {
		module.wakeMu.Unlock()
		t.Fatal("group message should hold wakeMu across the member turn.start RPC")
	}
	toolDone := make(chan struct{})
	go func() {
		module.handleBrainEvent(ctx, relay.BrainEvent{AssistantID: "bot-lauren", DeviceID: "brain-a", ThreadID: "brain-bot-lauren", Name: "puck.brain.toolCall",
			Payload: mustJSON(map[string]any{"turnId": "turn-lauren", "callId": "call-post", "tool": "post_group", "arguments": map[string]any{"groupId": group.ID, "text": "结论已出"}})})
		close(toolDone)
	}()
	// The tool call takes turnMu first and then needs wakeMu, which the
	// group message still holds. Once turnMu is taken the tool call is
	// parked behind the member RPC; only then is the RPC released.
	parked := time.Now().Add(5 * time.Second)
	for module.turnMu.TryLock() {
		module.turnMu.Unlock()
		if time.Now().After(parked) {
			t.Fatal("tool call never reached the brain event locks")
		}
		runtime.Gosched()
	}
	select {
	case <-toolDone:
		t.Fatal("tool call finished while the group message held wakeMu")
	default:
	}
	close(release)

	bound := time.After(5 * time.Second)
	for _, waiter := range []struct {
		name string
		done <-chan struct{}
	}{{"tool call", toolDone}} {
		select {
		case <-waiter.done:
		case <-bound:
			t.Fatalf("%s did not finish: mutual wait between group message and member tool call", waiter.name)
		}
	}
	select {
	case response := <-sendDone:
		if response.Error != nil || response.Outcome != "accepted" {
			t.Fatalf("group send = %+v", response)
		}
	case <-bound:
		t.Fatal("group message did not finish: mutual wait between group message and member tool call")
	}
	select {
	case <-toolResult:
	default:
		t.Fatal("post_group result was never forwarded to the brain")
	}
	var posted int
	_ = module.store.db.QueryRow(`SELECT count(*) FROM group_messages WHERE group_id=? AND role='assistant' AND author_assistant_id='bot-lauren'`, group.ID).Scan(&posted)
	if posted != 1 {
		t.Fatalf("Lauren posts = %d, want 1", posted)
	}
	sawPostGroupLock := false
	for _, entry := range trace.events(t) {
		if entry["event"] == "wake-lock" && entry["source"] == "post-group" {
			sawPostGroupLock = true
		}
	}
	if !sawPostGroupLock {
		t.Fatal("post_group wake lock was not traced")
	}
}
