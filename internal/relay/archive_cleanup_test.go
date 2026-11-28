package relay

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

type deferredSubsessionCleaner struct {
	started chan struct{}
	release chan struct{}
	done    chan struct{}
}

func (c *deferredSubsessionCleaner) Handle(context.Context, string, json.RawMessage) PuckResponse {
	return PuckResponse{Outcome: "accepted", Data: map[string]any{}}
}

func (c *deferredSubsessionCleaner) NoteThreadDisappeared(context.Context, string, string) {
	close(c.started)
	<-c.release
	close(c.done)
}

func TestArchiveResponseDoesNotWaitForSubsessionCleanup(t *testing.T) {
	r, err := New(Config{Token: "test-token", WebPIN: "012345", AllowedOrigins: []string{testOrigin}, PuckState: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	cleaner := &deferredSubsessionCleaner{started: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	r.SetPuckHandler(cleaner)
	server := httptest.NewServer(r.Handler())
	defer server.Close()
	defer func() {
		select {
		case <-cleaner.done:
		case <-time.After(5 * time.Second):
			t.Error("subsession cleanup did not finish")
		}
	}()
	agent := dialTest(t, server.URL, "")
	hello := agentHello()
	hello["capabilities"].(map[string]bool)["puckBrain"] = true
	sendJSON(t, agent, hello)
	readJSON(t, agent)
	web := dialTest(t, server.URL, testOrigin)
	sendJSON(t, web, webHello())
	readJSON(t, web)

	sendJSON(t, web, map[string]any{"type": "request", "v": 1, "requestId": "00000000-0000-4000-8000-000000000201", "deviceId": "mock-mac", "method": "thread.archive.update", "params": map[string]any{"threadId": "00000000-0000-4000-8000-000000000202", "archived": true}})
	archiveRequest := readJSON(t, agent)
	sendJSON(t, agent, map[string]any{"type": "response", "v": 1, "requestId": archiveRequest["requestId"], "outcome": "accepted", "data": map[string]any{}})
	select {
	case <-cleaner.started:
	case <-time.After(5 * time.Second):
		t.Fatal("archive did not start subsession cleanup")
	}
	response := readJSON(t, web)
	if response["outcome"] != "accepted" || response["requestId"] != "00000000-0000-4000-8000-000000000201" {
		t.Fatalf("archive response=%+v", response)
	}
	close(cleaner.release)
}
