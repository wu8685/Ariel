package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestClientCallHonorsTimeoutWithoutClosingConnection(t *testing.T) {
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
		<-time.After(200 * time.Millisecond)
	}))
	defer server.Close()

	owner, err := dialOwner(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), "http://fixture.invalid", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	started := time.Now()
	_, err = owner.callOnce(t.Context(), "puck.authorization.decide", "relay", map[string]any{}, 25*time.Millisecond)
	if err == nil || time.Since(started) > 150*time.Millisecond {
		t.Fatalf("call did not time out: elapsed=%s err=%v", time.Since(started), err)
	}
	if !transportError(err) {
		t.Fatalf("timeout must allow a fresh connection before retry: %v", err)
	}
	if owner.conn.CloseRead(context.Background()) == nil {
		t.Fatal("timed-out call must invalidate its websocket")
	}
}
