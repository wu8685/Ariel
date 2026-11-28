package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/wu8685/Ariel/internal/relay"
)

func TestP2WakeRestartCountsOnlyTargetBrain(t *testing.T) {
	stack := &stack{}
	stack.recordBrainTurn("target", "target-turn")
	stack.recordBrainTurn("other", "other-turn")
	selected := stack.drainBrainTurnsFor("target")
	if len(selected) != 1 || selected[0] != "target-turn" {
		t.Fatal("wake restart counted another assistant's accepted turn")
	}
	remaining := stack.drainBrainTurns()
	if len(remaining) != 1 || remaining[0] != "other-turn" {
		t.Fatal("scoped observation discarded unrelated accepted turns")
	}
	if len(stack.drainBrainTurnsFor("target")) != 0 {
		t.Fatal("an accepted turn was counted twice")
	}
}

func TestBrainHostObservesOnlyAcceptedTurnOnce(t *testing.T) {
	router, err := relay.New(relay.Config{Token: "test-token", WebPIN: "012345", AllowedOrigins: []string{"http://fixture.invalid"}, PuckState: "ready", HelloTimeout: time.Second, MutationTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(router.Handler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	agent, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.CloseNow()
	if err := wsjson.Write(ctx, agent, map[string]any{"type": "hello", "v": 1, "role": "agent", "token": "test-token", "deviceId": "mock-mac", "deviceName": "Fixture", "agentEpoch": "fixture", "adapterVersion": "fixture", "capabilities": map[string]bool{"autoLoad": false, "codexReady": true, "puckBrain": true}}); err != nil {
		t.Fatal(err)
	}
	var hello map[string]any
	if err := wsjson.Read(ctx, agent, &hello); err != nil || hello["type"] != "hello.ok" {
		t.Fatalf("agent hello=%v err=%v", hello["type"], err)
	}
	bridge := observeGroupBridge(ctx, router.PuckBridge())
	defer bridge.cancel()
	var mu sync.Mutex
	var observed []brainTurnObservation
	bridge.turnObserver = func(assistantID, clientMessageID, wakeKey string) {
		mu.Lock()
		defer mu.Unlock()
		observed = append(observed, brainTurnObservation{assistantID: assistantID, clientMessageID: clientMessageID, wakeKey: wakeKey})
	}
	if response := bridge.Forward(ctx, relay.Origin{Kind: "puck", AssistantID: "assistant-a", Trigger: "event"}, "", "puck.brain.turn.start", []byte(`{}`)); response.Error == nil {
		t.Fatal("invalid request unexpectedly accepted")
	}
	request := `{"assistantId":"assistant-a","threadId":"brain-a","clientMessageId":"00000000-0000-4000-8000-000000000001","text":"fixture","wakeKey":"authorization:auth-a:approve_once"}`
	done := make(chan relay.PuckResponse, 1)
	go func() {
		done <- bridge.Forward(ctx, relay.Origin{Kind: "puck", AssistantID: "assistant-a", Trigger: "event"}, "mock-mac", "puck.brain.turn.start", []byte(request))
	}()
	select {
	case response := <-done:
		code := ""
		if response.Error != nil {
			code = response.Error.Code
		}
		t.Fatalf("turn was not forwarded: outcome=%s code=%s", response.Outcome, code)
	case <-time.After(50 * time.Millisecond):
	}
	var forwarded map[string]any
	if err := wsjson.Read(ctx, agent, &forwarded); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(ctx, agent, map[string]any{"type": "response", "v": 1, "requestId": forwarded["requestId"], "outcome": "accepted", "data": map[string]any{"turnId": "brain-turn-a"}}); err != nil {
		t.Fatal(err)
	}
	if response := <-done; response.Outcome != "accepted" || response.Error != nil {
		t.Fatalf("turn response=%+v", response)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(observed) != 1 || observed[0].assistantID != "assistant-a" || observed[0].clientMessageID != "00000000-0000-4000-8000-000000000001" || observed[0].wakeKey != "authorization:auth-a:approve_once" {
		t.Fatalf("accepted turn observations=%+v", observed)
	}
}
