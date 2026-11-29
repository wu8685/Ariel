package main

import (
	"encoding/json"
	"testing"
)

func TestP2ToolObservationUsesStructuredAuthorizationResult(t *testing.T) {
	bridge := &groupBridge{}
	result, _ := json.Marshal(map[string]any{
		"contentItems": []map[string]any{
			{"text": `{"success":false,"code":"AUTHORIZATION_USED","authorizationId":"auth-fixture"}`},
		},
	})
	bridge.observeP2ToolResult("fixture-bot", result)
	if !bridge.observedP2Result("fixture-bot", "auth-fixture", "AUTHORIZATION_USED") {
		t.Fatal("structured authorization error was not observed")
	}
	if bridge.observedP2Result("other-bot", "auth-fixture", "AUTHORIZATION_USED") || bridge.observedP2Result("fixture-bot", "auth-other", "AUTHORIZATION_USED") || bridge.observedP2Result("fixture-bot", "auth-fixture", "AUTHORIZATION_EXPIRED") {
		t.Fatal("observation matched another bot, authorization or code")
	}
	bridge.observeP2ToolResult("fixture-bot", json.RawMessage(`{"contentItems":[{"text":"AUTHORIZATION_EXPIRED auth-fixture"}]}`))
	if bridge.observedP2Result("fixture-bot", "auth-fixture", "AUTHORIZATION_EXPIRED") {
		t.Fatal("model prose was treated as an authorization result")
	}
}
