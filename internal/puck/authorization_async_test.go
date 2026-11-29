package puck

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/wu8685/Ariel/internal/relay"
)

type ownerDecisionBlockingBridge struct {
	*fakeModuleBridge
	turnStarted  chan struct{}
	releaseTurn  chan struct{}
	turnReturned chan struct{}
	once         sync.Once
	returnOnce   sync.Once
}

func (b *ownerDecisionBlockingBridge) Forward(ctx context.Context, origin relay.Origin, deviceID, method string, params json.RawMessage) relay.PuckResponse {
	if method == "puck.brain.turn.start" {
		b.once.Do(func() { close(b.turnStarted) })
		select {
		case <-b.releaseTurn:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			b.returnOnce.Do(func() { close(b.turnReturned) })
			return relay.PuckResponse{Outcome: "rejected", Error: &relay.PuckError{Code: "OUTCOME_UNKNOWN", Message: "request context cancelled"}}
		}
		b.returnOnce.Do(func() { close(b.turnReturned) })
	}
	return b.fakeModuleBridge.Forward(ctx, origin, deviceID, method, params)
}

func Test0152P2OwnerDecisionTimeoutDoesNotCancelWake(t *testing.T) {
	bridge := &ownerDecisionBlockingBridge{fakeModuleBridge: &fakeModuleBridge{}, turnStarted: make(chan struct{}), releaseTurn: make(chan struct{}), turnReturned: make(chan struct{})}
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	module, err := NewModuleWithClock(t.TempDir(), bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	module.setBrainReadyForTest(true)
	ctx := context.Background()
	if err := module.store.CreateAssistant(ctx, Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "/brain", BrainThreadID: "brain-thread-a", ToolsetVersion: 15, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	service := NewAuthorizationService(module.store)
	service.now = clock.Now
	action := FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy", DeviceID: "exec-a", CWD: "/work", Arguments: json.RawMessage(`{"action":"deploy","reason":"fixture","deviceId":"exec-a","cwd":"/work"}`)}
	auth, err := service.Request(ctx, "assistant-a", action, nil, authorizationPendingTTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := module.store.UpsertMessage(ctx, Message{ID: "authorization-card:" + auth.ID, AssistantID: "assistant-a", Role: "assistant", Kind: "authorization", CardJSON: `{"cardState":"pending"}`}); err != nil {
		t.Fatal(err)
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type responseSnapshot struct {
		response relay.PuckResponse
		approved bool
	}
	response := make(chan responseSnapshot, 1)
	go func() {
		result := module.Handle(requestCtx, "puck.authorization.decide", mustJSON(map[string]any{"assistantId": "assistant-a", "authorizationId": auth.ID, "decision": "approve_once"}))
		stored, readErr := module.store.Authorization(ctx, "assistant-a", auth.ID)
		response <- responseSnapshot{response: result, approved: readErr == nil && stored.Status == "approved"}
	}()
	select {
	case <-bridge.turnStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("decision did not start authorization wake")
	}
	select {
	case result := <-response:
		if !result.approved || result.response.Error != nil {
			t.Fatal("decision did not commit before starting wake")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("decision response did not finish")
	}
	cancel()
	close(bridge.releaseTurn)
	var status, wakeCount string
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := module.store.db.QueryRow(`SELECT status,(SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?) FROM authorizations WHERE id=?`, "assistant-a", "authorization:"+auth.ID+":approve_once", auth.ID).Scan(&status, &wakeCount); err != nil {
			t.Fatal(err)
		}
		if status == "approved" && wakeCount == "0" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("authorization wake lost after request timeout: status=%s wakeCount=%s", status, wakeCount)
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-bridge.turnReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("authorization wake delivery did not finish")
	}
	cancel()
	if got := len(bridge.callsTo("puck.brain.turn.start")); got != 1 {
		t.Fatalf("wake delivery after request cancellation=%d", got)
	}
}

func Test0152P2CloseCancelsRootContextDelivery(t *testing.T) {
	initialGoroutines := runtime.NumGoroutine()
	bridge := &ownerDecisionBlockingBridge{fakeModuleBridge: &fakeModuleBridge{}, turnStarted: make(chan struct{}), releaseTurn: make(chan struct{}), turnReturned: make(chan struct{})}
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	module, err := NewModuleWithClock(t.TempDir(), bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	module.setBrainReadyForTest(true)
	ctx := context.Background()
	if err := module.store.CreateAssistant(ctx, Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "/brain", BrainThreadID: "brain-thread-a", ToolsetVersion: 15, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	service := NewAuthorizationService(module.store)
	service.now = clock.Now
	auth, err := service.Request(ctx, "assistant-a", FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy", DeviceID: "exec-a", CWD: "/work", Arguments: json.RawMessage(`{"action":"deploy","reason":"fixture","deviceId":"exec-a","cwd":"/work"}`)}, nil, authorizationPendingTTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := module.store.UpsertMessage(ctx, Message{ID: "authorization-card:" + auth.ID, AssistantID: "assistant-a", Role: "assistant", Kind: "authorization", CardJSON: `{"cardState":"pending"}`}); err != nil {
		t.Fatal(err)
	}
	response := make(chan relay.PuckResponse, 1)
	go func() {
		response <- module.Handle(ctx, "puck.authorization.decide", mustJSON(map[string]any{"assistantId": "assistant-a", "authorizationId": auth.ID, "decision": "approve_once"}))
	}()
	select {
	case <-bridge.turnStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("decision did not start root-context wake")
	}
	closed := make(chan error, 1)
	go func() { closed <- module.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("root-context wake prevented Relay shutdown")
	}
	select {
	case <-response:
	default:
		t.Fatal("decision goroutine remained blocked after shutdown")
	}
	if ctx := module.rootCtx; ctx.Err() == nil {
		t.Fatal("root delivery context remained active after shutdown")
	}
	select {
	case <-bridge.turnReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("root-context delivery goroutine remained active after shutdown")
	}
	waitFor(t, func() bool { return runtime.NumGoroutine() <= initialGoroutines })
}
