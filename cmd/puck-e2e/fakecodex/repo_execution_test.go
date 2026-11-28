package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryCommandsRunOnlyInExecutionThreads(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(root, "state.json"))
	t.Setenv("PATH", root)
	ledger := filepath.Join(root, "ledger")
	t.Setenv("PUCK_TEST_LEDGER", ledger)
	if err := os.WriteFile(filepath.Join(root, "gh"), []byte("#!/bin/sh\nprintf done >> \"$PUCK_TEST_LEDGER\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	item, _ := json.Marshal(map[string]any{"item": map[string]any{"content": []map[string]any{{"text": "gh pr merge 27 -R owner/repo --squash --match-head-commit 0123456789abcdef0123456789abcdef01234567"}}}})
	brain := storedThread{ID: "brain", CWD: root, Brain: true, Turns: []storedTurn{{Items: []json.RawMessage{item}}}}
	execution := storedThread{ID: "execution", CWD: root, Turns: brain.Turns}
	saveThread(brain)
	saveThread(execution)
	instance := &rpc{}
	instance.executePromptCommands(brain.ID)
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Fatal("brain instruction bypassed the Relay execution path")
	}
	instance.executePromptCommands(execution.ID)
	body, err := os.ReadFile(ledger)
	if err != nil || string(body) != "done" {
		t.Fatalf("execution command did not run exactly once: err=%v", err)
	}
}

func TestRepositoryAuthorizationResultShapes(t *testing.T) {
	for _, result := range []map[string]any{
		{"authorizationId": "auth-fixture", "code": "AUTHORIZATION_USED"},
		{"authorizationId": "auth-fixture", "code": "AUTHORIZATION_REQUIRED"},
		{"success": true, "data": map[string]any{"authorizationId": "auth-fixture", "approved": true, "decision": "rule"}},
	} {
		if got := repoAuthorizationID(result); got != "auth-fixture" {
			t.Fatal("fake brain lost the authorization id from the tool result")
		}
	}
}
