package puck

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"
)

// Wake tracing is log-only (#109). It records how long wake paths wait for
// and hold wakeMu, and each member pump that runs while the lock is held, so
// a stalled member RPC shows up as a start line without a matching end line.
var wakeTraceLogger atomic.Pointer[slog.Logger]

func init() {
	wakeTraceLogger.Store(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
}

func wakeTrace(event string, attrs ...any) {
	wakeTraceLogger.Load().Info("puck-wake-trace", append([]any{"event", event}, attrs...)...)
}

func wakeMemberDigest(assistantID string) string {
	digest := sha256.Sum256([]byte(assistantID))
	return fmt.Sprintf("%x", digest[:6])
}

type wakeLockSpan struct {
	source    string
	requested time.Time
	acquired  time.Time
	members   int
}

func (m *Module) lockWakeTraced(source string) *wakeLockSpan {
	span := &wakeLockSpan{source: source, requested: time.Now()}
	m.wakeMu.Lock()
	span.acquired = time.Now()
	return span
}

func (m *Module) unlockWakeTraced(span *wakeLockSpan) {
	held := time.Since(span.acquired)
	m.wakeMu.Unlock()
	wakeTrace("wake-lock", "source", span.source,
		"waitMs", span.acquired.Sub(span.requested).Milliseconds(),
		"holdMs", held.Milliseconds(), "members", span.members)
}

// pumpMemberTraced must be called with wakeMu held.
func (m *Module) pumpMemberTraced(ctx context.Context, span *wakeLockSpan, assistantID string) {
	span.members++
	member := wakeMemberDigest(assistantID)
	before := m.pendingTurn(assistantID).turnID
	started := time.Now()
	wakeTrace("wake-member-start", "source", span.source, "member", member, "busy", before != "")
	m.pumpLocked(ctx, assistantID)
	after := m.pendingTurn(assistantID).turnID
	result := "idle"
	switch {
	case before != "":
		result = "busy"
	case after != "":
		result = "turn-started"
	}
	wakeTrace("wake-member-end", "source", span.source, "member", member,
		"durationMs", time.Since(started).Milliseconds(), "result", result)
}

// traceToolLockWait logs only slow lock acquisition on the brain event path.
func traceToolLockWait(assistantID, tool string, turnWait, wakeWait time.Duration) {
	if turnWait+wakeWait < 50*time.Millisecond {
		return
	}
	wakeTrace("tool-lock-wait", "member", wakeMemberDigest(assistantID), "tool", tool,
		"turnMuWaitMs", turnWait.Milliseconds(), "wakeMuWaitMs", wakeWait.Milliseconds())
}
