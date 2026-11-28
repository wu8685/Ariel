package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestClientCallTimeoutDoesNotReplayMutation(t *testing.T) {
	var received atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		conn, err := websocket.Accept(writer, request, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_ = conn.Write(request.Context(), websocket.MessageText, []byte(`{"type":"hello.ok"}`))
		if _, _, err := conn.Read(request.Context()); err != nil {
			return
		}
		received.Add(1)
		<-time.After(200 * time.Millisecond)
	}))
	defer server.Close()

	owner, err := dialOwner(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), "http://fixture.invalid", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	started := time.Now()
	_, err = owner.call(t.Context(), "puck.authorization.decide", "relay", map[string]any{}, 25*time.Millisecond)
	if err == nil || time.Since(started) > time.Second {
		t.Fatalf("call did not time out: elapsed=%s err=%v", time.Since(started), err)
	}
	if received.Load() != 1 {
		t.Fatalf("mutation replayed after an unknown outcome: requests=%d", received.Load())
	}
	if owner.conn.CloseRead(context.Background()) == nil {
		t.Fatal("timed-out call must invalidate its websocket")
	}
}
