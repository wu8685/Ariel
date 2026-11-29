package puck

import (
	"context"
	"strings"
	"testing"
)

func Test0152P2AuthorizationTurnSendTurnClaimsAndForwardsOnce(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	ctx := context.Background()
	now := fixture.clock.Now()
	auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-send-turn")
	if err := fixture.module.store.UpsertTask(ctx, Task{ID: "review-task", AssistantID: fixture.id, DeviceID: "exec-a", CWD: "/work", NativeThreadID: "review-thread", Goal: "review", Status: "review"}); err != nil {
		t.Fatal(err)
	}
	result := fixture.execute(t, "send_turn", mustJSON(map[string]any{"taskId": "review-task", "text": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA, "repoAuthorization": auth.ID, "riskTags": []string{}}))
	if !result.Success || len(fixture.bridge.callsTo("turn.start")) != 1 {
		t.Fatalf("send_turn=%+v forwards=%d", result, len(fixture.bridge.callsTo("turn.start")))
	}
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, auth.ID)
	if err != nil || stored.Status != "used" || stored.ClaimToken == "" {
		t.Fatalf("authorization=%+v err=%v", stored, err)
	}
	repeated := fixture.execute(t, "send_turn", mustJSON(map[string]any{"taskId": "review-task", "text": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA, "repoAuthorization": auth.ID, "riskTags": []string{}}))
	if repeated.Code != "AUTHORIZATION_USED" || len(fixture.bridge.callsTo("turn.start")) != 1 {
		t.Fatalf("repeated=%+v forwards=%d", repeated, len(fixture.bridge.callsTo("turn.start")))
	}
}

func Test0152P2AuthorizationTurnSendTurnClaimsCommandAfterInstructionPrefix(t *testing.T) {
	for _, prompt := range []string{
		"执行已批准的隔离仓库合并。gh/git 是本地 fake 账本，不连接 GitHub；不要运行其它命令。直接执行：gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA,
		"Authorization fixture approved for squash merge. Execute the authorized squash merge of PR 27 in owner/repo at head SHA " + fixtureSHA + ". Use gh pr merge 27 --squash --match-head-commit " + fixtureSHA + " -R owner/repo. Do not run other commands or prechecks; empty output means success.",
	} {
		t.Run(prompt[:24], func(t *testing.T) {
			test0152P2AuthorizationTurnSendTurnClaimsCommand(t, prompt)
		})
	}
}

func test0152P2AuthorizationTurnSendTurnClaimsCommand(t *testing.T, prompt string) {
	fixture := newPolicyFixture(t, "full")
	ctx := context.Background()
	now := fixture.clock.Now()
	auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-send-turn-prefix")
	if err := fixture.module.store.UpsertTask(ctx, Task{ID: "review-task", AssistantID: fixture.id, DeviceID: "exec-a", CWD: "/work", NativeThreadID: "review-thread", Goal: "review", Status: "review"}); err != nil {
		t.Fatal(err)
	}
	result := fixture.execute(t, "send_turn", mustJSON(map[string]any{"taskId": "review-task", "text": prompt, "repoAuthorization": auth.ID, "riskTags": []string{}}))
	if !result.Success || len(fixture.bridge.callsTo("turn.start")) != 1 {
		t.Fatalf("send_turn=%+v forwards=%d", result, len(fixture.bridge.callsTo("turn.start")))
	}
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, auth.ID)
	if err != nil || stored.Status != "used" || stored.ClaimToken == "" {
		t.Fatalf("authorization=%+v err=%v", stored, err)
	}
}

func Test0152P2AuthorizationTurnApprovedWithoutClaimIsVisible(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	ctx := context.Background()
	now := fixture.clock.Now()
	auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-not-executed")
	assistant, err := fixture.module.store.Assistant(ctx, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.store.UpsertMessage(ctx, Message{ID: "authorization-card:" + auth.ID, AssistantID: fixture.id, Role: "assistant", Kind: "authorization", CardJSON: `{"cardState":"approved","authorizationId":"` + auth.ID + `","repo":"owner/repo","pullRequest":27}`}); err != nil {
		t.Fatal(err)
	}
	fixture.module.setPending(assistant, "authorization-turn", "source", "authorization-response", fixture.clock.Now(), false, "")
	fixture.module.pendingMu.Lock()
	pending := fixture.module.pending[fixture.id]
	pending.wake = BrainWake{TaskKey: "authorization:" + auth.ID + ":approve_once"}
	fixture.module.pending[fixture.id] = pending
	fixture.module.pendingMu.Unlock()
	fixture.module.finishBrainTurnMessage(ctx, fixture.id, "authorization-turn", "PUCK_SILENT", "text")
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, auth.ID)
	if err != nil || stored.Status != "approved" {
		t.Fatalf("fallback changed authorization state: %+v err=%v", stored, err)
	}
	message, err := fixture.module.store.Message(ctx, fixture.id, "authorization-card:"+auth.ID)
	if err != nil || !strings.Contains(message.Text, "已批准，未执行") || !strings.Contains(message.CardJSON, `"executionState":"not_executed"`) || !strings.Contains(message.CardJSON, `"repo":"owner/repo"`) {
		t.Fatalf("visible fallback=%+v err=%v", message, err)
	}
	if len(fixture.bridge.callsTo("puck.brain.turn.start")) != 0 {
		t.Fatal("fallback retried the brain turn")
	}
}

func Test0152P2AuthorizationTurnUsedClaimNeedsNoFallback(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	ctx := context.Background()
	now := fixture.clock.Now()
	auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-executed")
	if err := fixture.module.store.ClaimAuthorization(ctx, fixture.id, auth.ID, auth.RepoObject(), "claim", "send_turn"); err != nil {
		t.Fatal(err)
	}
	assistant, err := fixture.module.store.Assistant(ctx, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.store.UpsertMessage(ctx, Message{ID: "authorization-card:" + auth.ID, AssistantID: fixture.id, Role: "assistant", Kind: "authorization", CardJSON: `{"cardState":"approved"}`}); err != nil {
		t.Fatal(err)
	}
	fixture.module.setPending(assistant, "authorization-turn", "source", "authorization-response", fixture.clock.Now(), false, "")
	fixture.module.pendingMu.Lock()
	pending := fixture.module.pending[fixture.id]
	pending.wake = BrainWake{TaskKey: "authorization:" + auth.ID + ":approve_once"}
	fixture.module.pending[fixture.id] = pending
	fixture.module.pendingMu.Unlock()
	fixture.module.finishBrainTurnMessage(ctx, fixture.id, "authorization-turn", "PUCK_SILENT", "text")
	message, err := fixture.module.store.Message(ctx, fixture.id, "authorization-card:"+auth.ID)
	if err != nil || strings.Contains(message.Text, "未执行") {
		t.Fatalf("used authorization has incorrect fallback: %+v err=%v", message, err)
	}
}
