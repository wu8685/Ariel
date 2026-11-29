package puck

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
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

func Test0152P2ClaimRecordsActualTool(t *testing.T) {
	for _, tool := range []string{"start_task", "send_turn"} {
		t.Run(tool, func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			ctx := context.Background()
			now := fixture.clock.Now()
			auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-tool-name")
			command := "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA
			arguments := map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "merge fixture", "prompt": command, "repoAuthorization": auth.ID, "riskTags": []string{}}
			if tool == "send_turn" {
				if err := fixture.module.store.UpsertTask(ctx, Task{ID: "review-task", AssistantID: fixture.id, DeviceID: "exec-a", CWD: "/work", NativeThreadID: "review-thread", Status: "review"}); err != nil {
					t.Fatal(err)
				}
				arguments = map[string]any{"taskId": "review-task", "text": command, "repoAuthorization": auth.ID, "riskTags": []string{}}
			}
			result := fixture.execute(t, tool, mustJSON(arguments))
			if !result.Success {
				t.Fatalf("execution rejected: %s", result.Code)
			}
			stored, err := fixture.module.store.Authorization(ctx, fixture.id, auth.ID)
			if err != nil || stored.ClaimedTool != tool || stored.Status != "used" {
				t.Fatalf("claimed tool=%q want=%q err=%v", stored.ClaimedTool, tool, err)
			}
		})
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

func Test0152P2AuthorizationTurnGroupNoticeSurvivesBrainReply(t *testing.T) {
	for _, test := range []struct{ name, text, wantReply string }{
		{"empty", "", "完成。"},
		{"placeholder", "正在处理…", "完成。"},
		{"text", "fixture brain reply", "fixture brain reply"},
		{"silent", "PUCK_SILENT", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			module.setBrainReadyForTest(false)
			ctx := context.Background()
			assistant, err := module.store.Assistant(ctx, group.Members[0].AssistantID)
			if err != nil {
				t.Fatal(err)
			}
			auth := Authorization{
				ID: "auth-group-notice", AssistantID: assistant.ID, ActionJSON: "{}", ActionHash: "fixture",
				RulesHit: "[]", Status: "approved", Kind: "decision", IssuedBy: "card",
				ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA,
				GroupID: group.ID, ChainKey: "group:frozen", GroupMessageID: "group-message",
				ExpiresAt: module.now().Add(time.Minute),
			}
			if err := module.store.InsertAuthorization(ctx, auth); err != nil {
				t.Fatal(err)
			}
			if err := module.store.UpsertGroupMessage(ctx, GroupMessage{ID: "authorization-response", GroupID: group.ID, Role: "assistant", AuthorAssistantID: assistant.ID, Kind: "processing", Text: "正在处理…"}); err != nil {
				t.Fatal(err)
			}
			module.setPending(assistant, "authorization-turn", auth.GroupMessageID, "authorization-response", module.now(), false, group.ID)
			module.pendingMu.Lock()
			pending := module.pending[assistant.ID]
			pending.wake = BrainWake{TaskKey: "authorization:" + auth.ID + ":approve_once"}
			pending.chainKey = auth.ChainKey
			module.pending[assistant.ID] = pending
			module.pendingMu.Unlock()
			module.finishBrainTurnMessage(ctx, assistant.ID, pending.turnID, test.text, "text")
			notice, err := module.store.GroupMessage(ctx, group.ID, "authorization-notice:"+auth.ID)
			if err != nil || notice.Kind != "notice" || !strings.Contains(notice.Text, "已批准，未执行") {
				t.Fatalf("unclaimed authorization group notice is missing: %v", err)
			}
			reply, err := module.store.GroupMessage(ctx, group.ID, pending.responseID)
			if test.wantReply == "" {
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("silent brain reply still present: %v", err)
				}
			} else if err != nil || reply.Text != test.wantReply || reply.ID == notice.ID {
				t.Fatalf("notice replaced the brain reply: %v", err)
			}
			module.noteUnclaimedAuthorizationTurn(ctx, assistant.ID, pending)
			var notices int
			if err := module.store.db.QueryRow(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND kind='notice'`, group.ID).Scan(&notices); err != nil || notices != 1 {
				t.Fatalf("notice was not idempotent: count=%d err=%v", notices, err)
			}
			stored, err := module.store.Authorization(ctx, assistant.ID, auth.ID)
			if err != nil || stored.Status != "approved" {
				t.Fatalf("notice changed authorization: %v", err)
			}
			if len(bridge.callsTo("puck.brain.turn.start")) != 0 {
				t.Fatal("notice retried the brain turn")
			}
		})
	}
}

func Test0152P2AuthorizationTurnGroupNoticeUsesFrozenOrigin(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	assistantID := group.Members[0].AssistantID
	other := Group{ID: "unrelated-group", Name: "fixture", Members: group.Members}
	if err := module.store.CreateGroup(ctx, other); err != nil {
		t.Fatal(err)
	}
	auth := Authorization{
		ID: "auth-frozen-notice", AssistantID: assistantID, ActionJSON: "{}", ActionHash: "fixture",
		RulesHit: "[]", Status: "approved", Kind: "decision", IssuedBy: "card",
		ActionType: "repo:squash_merge", Repo: "owner/repo", GroupID: group.ID,
		ChainKey: "group:frozen", GroupMessageID: "origin", ExpiresAt: module.now().Add(time.Minute),
	}
	if err := module.store.InsertAuthorization(ctx, auth); err != nil {
		t.Fatal(err)
	}
	pending := pendingBrainTurn{groupID: other.ID, responseID: "other-response", wake: BrainWake{TaskKey: "authorization:" + auth.ID + ":approve_once"}}
	module.noteUnclaimedAuthorizationTurn(ctx, assistantID, pending)
	notice, err := module.store.GroupMessage(ctx, group.ID, "authorization-notice:"+auth.ID)
	if err != nil || !strings.Contains(notice.Text, "已批准，未执行") {
		t.Fatalf("frozen group notice missing: %v", err)
	}
	messages, err := module.store.GroupMessages(ctx, other.ID)
	if err != nil || len(messages) != 0 {
		t.Fatalf("notice leaked to unrelated group: count=%d err=%v", len(messages), err)
	}
	var chains, wakes int
	if err := module.store.db.QueryRow(`SELECT COUNT(*) FROM group_relay_chains`).Scan(&chains); err != nil {
		t.Fatal(err)
	}
	if err := module.store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes`).Scan(&wakes); err != nil {
		t.Fatal(err)
	}
	if chains != 0 || wakes != 0 {
		t.Fatalf("notice created chain or wake: chains=%d wakes=%d", chains, wakes)
	}
}
