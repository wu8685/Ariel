package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func Test0152GateRefreshesOwnerBeforeInterrupt(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		conn, err := websocket.Accept(writer, request, &websocket.AcceptOptions{OriginPatterns: []string{"fixture.invalid"}})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		var hello map[string]any
		if wsjson.Read(request.Context(), conn, &hello) != nil {
			return
		}
		connections.Add(1)
		if wsjson.Write(request.Context(), conn, map[string]any{"type": "hello.ok"}) != nil {
			return
		}
		for {
			var call map[string]any
			if wsjson.Read(request.Context(), conn, &call) != nil {
				return
			}
			if wsjson.Write(request.Context(), conn, map[string]any{"requestId": call["requestId"], "outcome": "accepted"}) != nil {
				return
			}
		}
	}))
	defer server.Close()
	owner, err := dialOwner(t.Context(), strings.Replace(server.URL, "http:", "ws:", 1), "https://fixture.invalid", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	owner.Close()
	gate := &resultGate{reached: make(chan struct{}), release: make(chan struct{})}
	close(gate.reached)
	run := &runner{ctx: t.Context(), client: owner, step: time.Second}
	if !run.waitGate(gate) {
		t.Fatal("reached gate did not prepare an owner connection")
	}
	if connections.Load() != 2 {
		t.Fatal("interrupt fixture reused a connection that expired while waiting for the model")
	}
	result, err := owner.callOnce(t.Context(), "puck.group.list", "relay", map[string]any{}, time.Second)
	if err != nil || outcomeCode(result) != "accepted" {
		t.Fatal("fresh owner connection cannot issue the next request")
	}
}
