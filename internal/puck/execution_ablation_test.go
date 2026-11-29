package puck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func Test0152P2ExecutionGuardDoesNotScanHandoffAtClaim(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	ctx := context.Background()
	now := fixture.clock.Now()
	auth := approvedRepoAuthorization(t, fixture.module.store, &now, "handoff-claim")
	threadID := "11111111-2222-4333-8444-555555555555"
	history := "gh pr merge 28 -R owner/repo --squash --match-head-commit " + fixtureSHA
	if err := fixture.module.store.UpsertTask(ctx, Task{ID: "historical-task", AssistantID: fixture.id, SourceMessageID: "historical-source", DeviceID: "exec-a", CWD: "/work/history", NativeThreadID: threadID, Goal: history, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	prompt := "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA
	result := fixture.execute(t, "start_task", mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "current fixture", "prompt": prompt, "referenceThreads": []string{threadID}, "repoAuthorization": auth.ID}))
	if !result.Success || len(fixture.bridge.callsTo("thread.bootstrap")) != 1 {
		t.Fatalf("historical metadata blocked the current authorized command: %s", result.Code)
	}
	var params struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(fixture.bridge.callsTo("thread.bootstrap")[0]), &params); err != nil || !strings.Contains(params.Text, history) {
		t.Fatal("fixture did not attach the historical command as reference metadata")
	}
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, auth.ID)
	if err != nil || stored.Status != "used" {
		t.Fatal("the current command did not claim its repository authorization")
	}
}

func Test0152P2LegacyToolsetRepoActionScopeInvalidForExecution(t *testing.T) {
	for _, tool := range []string{"start_task", "send_turn"} {
		t.Run(tool, func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			ctx := context.Background()
			if _, err := fixture.module.store.db.ExecContext(ctx, "UPDATE assistants SET toolset_version=14 WHERE id=?", fixture.id); err != nil {
				t.Fatal(err)
			}
			var arguments map[string]any
			if tool == "start_task" {
				arguments = map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "fixture", "prompt": "ordinary fixture", "repoAuthorization": "legacy-unsupported-field"}
			} else {
				if err := fixture.module.store.UpsertTask(ctx, Task{ID: "legacy-task", AssistantID: fixture.id, DeviceID: "exec-a", CWD: "/work", NativeThreadID: "legacy-thread", Goal: "fixture", Status: "running"}); err != nil {
					t.Fatal(err)
				}
				arguments = map[string]any{"taskId": "legacy-task", "text": "ordinary fixture", "repoAuthorization": "legacy-unsupported-field"}
			}
			result := fixture.execute(t, tool, mustJSON(arguments))
			if result.Success || result.Code != "INVALID_ARGUMENT" || len(fixture.bridge.callsTo("thread.bootstrap"))+len(fixture.bridge.callsTo("turn.start")) != 0 {
				t.Fatalf("toolset 14 accepted repository authorization on %s: %s", tool, result.Code)
			}
		})
	}
}
