package relay

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func Test0152P2RespondInteractionRequiresUserDecision(t *testing.T) {
	router, err := New(Config{Token: "test-token", WebPIN: "012345", AllowedOrigins: []string{testOrigin}, PuckState: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(router.Handler())
	defer server.Close()
	agent := dialTest(t, server.URL, "")
	defer agent.Close(1000, "")
	hello := agentHello()
	hello["capabilities"].(map[string]bool)["puckBrain"] = true
	sendJSON(t, agent, hello)
	readJSON(t, agent)
	result := router.PuckBridge().Forward(context.Background(), Origin{Kind: "puck", AssistantID: "assistant-a", Trigger: "tool"}, "mock-mac", "interaction.respond", json.RawMessage(`{"requestId":"fixture","decision":"accept"}`))
	if result.Error == nil || result.Error.Code != "UNAUTHORIZED" {
		t.Fatalf("response=%+v", result)
	}
}
