package puck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

func (f policyFixture) execute(t *testing.T, tool string, raw json.RawMessage) pucktools.ToolResult {
	t.Helper()
	return f.module.tools.Execute(context.Background(), pucktools.Call{AssistantID: f.id, Tool: tool, Arguments: json.RawMessage(raw)})
}

func (f policyFixture) startMerge(id string) pucktools.ToolResult {
	prompt := "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA
	raw := map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "merge fixture", "prompt": prompt}
	if id != "" {
		raw["repoAuthorization"] = id
	}
	return f.module.tools.Execute(context.Background(), pucktools.Call{AssistantID: f.id, Tool: "start_task", Arguments: mustJSON(raw)})
}

func (f *fakeModuleBridge) callsTo(method string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []string
	for index, actual := range f.calls {
		if actual == method {
			calls = append(calls, string(f.params[index]))
		}
	}
	return calls
}

func Test0152P2ExecutionGuardRequiresRepoAuthorization(t *testing.T) {
	t.Run("retarget_and_existing_task_paths", func(t *testing.T) {
		for _, provided := range []bool{false, true} {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			auth := approvedRepoAuthorization(t, fixture.module.store, &now, randomID("auth"))
			taskID := newUUID()
			if err := fixture.module.store.UpsertTask(context.Background(), Task{ID: taskID, AssistantID: fixture.id, DeviceID: "exec-a", CWD: "/work", NativeThreadID: "thread-old", Goal: "g", Status: "review"}); err != nil {
				t.Fatal(err)
			}
			arguments := map[string]any{"clientTaskId": taskID, "deviceId": "exec-a", "cwd": "/work/retarget", "goal": "g", "prompt": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA}
			if provided {
				arguments["repoAuthorization"] = auth.ID
			}
			result := fixture.execute(t, "start_task", mustJSON(arguments))
			if provided {
				if !result.Success || len(fixture.bridge.callsTo("thread.bootstrap")) != 1 {
					t.Fatal("retarget did not claim and forward once")
				}
				repeated := fixture.execute(t, "start_task", mustJSON(arguments))
				if repeated.Code != "AUTHORIZATION_USED" || repeated.AuthorizationID != auth.ID || len(fixture.bridge.callsTo("thread.bootstrap")) != 1 {
					t.Fatal("used authorization was accepted on the existing task path")
				}
				delete(arguments, "repoAuthorization")
				existing := fixture.execute(t, "start_task", mustJSON(arguments))
				if !existing.Success || len(fixture.bridge.callsTo("thread.bootstrap")) != 1 {
					t.Fatal("existing task path did not return the task without forwarding")
				}
			} else if result.Code != "AUTHORIZATION_REQUIRED" || len(fixture.bridge.callsTo("thread.bootstrap")) != 0 {
				t.Fatal("retarget bypassed B7")
			}
		}
	})
	for _, test := range []struct{ name, permission string }{{"start_task", "full"}, {"send_turn", "full"}, {"regression", "ask"}} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPolicyFixture(t, test.permission)
			if test.name == "send_turn" {
				if err := fixture.module.store.UpsertTask(context.Background(), Task{ID: "task-a", AssistantID: fixture.id, DeviceID: "exec-a", CWD: "/work", NativeThreadID: "thread-a", Goal: "g", Status: "review"}); err != nil {
					t.Fatal(err)
				}
				result := fixture.execute(t, "send_turn", json.RawMessage(`{"taskId":"task-a","text":"gh pr merge 27 -R owner/repo --squash --match-head-commit `+fixtureSHA+`"}`))
				if result.Code != "AUTHORIZATION_REQUIRED" || result.AuthorizationID == "" || len(fixture.bridge.callsTo("turn.start")) != 0 {
					t.Fatalf("result=%+v forwards=%d", result, len(fixture.bridge.callsTo("turn.start")))
				}
			} else if test.name == "regression" {
				result := fixture.execute(t, "start_task", json.RawMessage(`{"deviceId":"exec-a","cwd":"/work","goal":"ordinary","prompt":"run deterministic tests"}`))
				if !result.Success {
					t.Fatalf("ordinary task changed behavior: %+v", result)
				}
			} else {
				result := fixture.startMerge("")
				if result.Code != "AUTHORIZATION_REQUIRED" || result.AuthorizationID == "" || len(fixture.bridge.callsTo("thread.bootstrap")) != 0 {
					t.Fatalf("result=%+v forwards=%d", result, len(fixture.bridge.callsTo("thread.bootstrap")))
				}
			}
		})
	}
	t.Run("approved_start_send_and_reuse", func(t *testing.T) {
		for _, tool := range []string{"start_task", "send_turn", "continueReusableTask"} {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			auth := approvedRepoAuthorization(t, fixture.module.store, &now, randomID("auth"))
			if tool != "start_task" {
				if err := fixture.module.store.UpsertTask(context.Background(), Task{ID: "task-a", AssistantID: fixture.id, DeviceID: "exec-a", CWD: "/work", NativeThreadID: "thread-a", Goal: "g", Status: "review"}); err != nil {
					t.Fatal(err)
				}
			}
			var result pucktools.ToolResult
			switch tool {
			case "start_task":
				result = fixture.startMerge(auth.ID)
			case "send_turn":
				result = fixture.execute(t, "send_turn", mustJSON(map[string]any{"taskId": "task-a", "text": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA, "repoAuthorization": auth.ID}))
			case "continueReusableTask":
				result = fixture.execute(t, "start_task", mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "merge fixture", "prompt": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA, "repoAuthorization": auth.ID}))
			}
			if !result.Success {
				t.Fatalf("tool=%s result=%+v", tool, result)
			}
			stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, auth.ID)
			if stored.Status != "used" {
				t.Fatalf("tool=%s authorization=%s", tool, stored.Status)
			}
		}
	})
	t.Run("terminal_status_before_same_target_idempotency", func(t *testing.T) {
		for _, tool := range []string{"start_task", "send_turn"} {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			auth := approvedRepoAuthorization(t, fixture.module.store, &now, randomID("auth"))
			task := Task{ID: "task-a", AssistantID: fixture.id, SourceMessageID: "message-a", DeviceID: "exec-a", CWD: "/work", NativeThreadID: "thread-a", Goal: "merge fixture", Status: "review"}
			if err := fixture.module.store.UpsertTask(context.Background(), task); err != nil {
				t.Fatal(err)
			}
			arguments := map[string]any{
				"deviceId": "exec-a", "cwd": "/work", "goal": "merge fixture",
				"prompt":            "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA,
				"repoAuthorization": auth.ID,
			}
			call := pucktools.Call{AssistantID: fixture.id, Tool: tool, Arguments: mustJSON(arguments)}
			if tool == "start_task" {
				call.SourceMessageID = task.SourceMessageID
			} else {
				delete(arguments, "deviceId")
				delete(arguments, "cwd")
				delete(arguments, "goal")
				arguments["text"] = arguments["prompt"]
				delete(arguments, "prompt")
				arguments["taskId"] = task.ID
				call.Arguments = mustJSON(arguments)
			}
			var authID string
			if err := fixture.module.store.db.QueryRow(`UPDATE authorizations SET status='used' WHERE id=? RETURNING id`, auth.ID).Scan(&authID); err != nil || authID != auth.ID {
				t.Fatal(err)
			}
			result := fixture.module.tools.Execute(context.Background(), call)
			if result.Code != "AUTHORIZATION_USED" || result.AuthorizationID != auth.ID || len(fixture.bridge.callsTo("thread.bootstrap")) != 0 || len(fixture.bridge.callsTo("turn.start")) != 0 {
				t.Fatalf("tool=%s result=%+v bootstrap=%d turn=%d", tool, result, len(fixture.bridge.callsTo("thread.bootstrap")), len(fixture.bridge.callsTo("turn.start")))
			}
		}
	})
	t.Run("mismatch", func(t *testing.T) {
		fixture := newPolicyFixture(t, "full")
		now := fixture.clock.Now()
		auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-mismatch")
		result := fixture.execute(t, "start_task", mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "g", "prompt": "gh release create v1 -R owner/repo --target " + fixtureSHA, "repoAuthorization": auth.ID}))
		if result.Code != "AUTHORIZATION_REQUIRED" || result.AuthorizationID == "" {
			t.Fatalf("mismatch=%+v", result)
		}
		var raw string
		if err := fixture.module.store.db.QueryRow(`SELECT card_json FROM conversation_messages WHERE id=?`, "authorization-card:"+result.AuthorizationID).Scan(&raw); err != nil || !strings.Contains(raw, "mismatch") {
			t.Fatalf("mismatch card=%s err=%v", raw, err)
		}
	})
}

func Test0152P2UsedAuthReturnsErrorNotB7Card(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	now := fixture.clock.Now()
	auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-used")
	if first := fixture.startMerge(auth.ID); !first.Success {
		t.Fatal(first.Code)
	}
	before := len(fixture.bridge.callsTo("thread.bootstrap"))
	result := fixture.startMerge(auth.ID)
	if result.Code != "AUTHORIZATION_USED" || result.AuthorizationID != auth.ID || len(fixture.bridge.callsTo("thread.bootstrap")) != before {
		t.Fatalf("result=%+v forwards=%d", result, len(fixture.bridge.callsTo("thread.bootstrap")))
	}
	var cards int
	if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE b7=1`).Scan(&cards); err != nil || cards != 0 {
		t.Fatalf("new B7 cards=%d err=%v", cards, err)
	}
}

func Test0152P2RepeatedStartTaskDoesNotForwardOrClaimNewAuthorization(t *testing.T) {
	for _, provided := range []bool{false, true} {
		fixture := newPolicyFixture(t, "full")
		arguments := map[string]any{"clientTaskId": newUUID(), "deviceId": "exec-a", "cwd": "/work", "goal": "merge fixture", "prompt": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA}
		first := fixture.execute(t, "start_task", mustJSON(arguments))
		if first.Code != "AUTHORIZATION_REQUIRED" || len(fixture.bridge.callsTo("thread.bootstrap")) != 0 {
			t.Fatalf("first call=%+v", first)
		}
		if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": first.AuthorizationID, "decision": "approve_once"})); err != nil {
			t.Fatal(err)
		}
		if len(fixture.bridge.callsTo("thread.bootstrap")) != 1 {
			t.Fatalf("approved call forwards=%d", len(fixture.bridge.callsTo("thread.bootstrap")))
		}
		var authorization Authorization
		if provided {
			now := fixture.clock.Now()
			authorization = approvedRepoAuthorization(t, fixture.module.store, &now, randomID("auth"))
			arguments["repoAuthorization"] = authorization.ID
		}
		forwardCount := len(fixture.bridge.callsTo("thread.bootstrap"))
		repeated := fixture.execute(t, "start_task", mustJSON(arguments))
		if !repeated.Success || len(fixture.bridge.callsTo("thread.bootstrap")) != forwardCount {
			t.Fatalf("repeated call=%+v forwards=%d", repeated, len(fixture.bridge.callsTo("thread.bootstrap")))
		}
		if provided {
			stored, err := fixture.module.store.Authorization(context.Background(), fixture.id, authorization.ID)
			if err != nil || stored.Status != "approved" {
				t.Fatalf("deduplicated call claimed a new authorization: %+v err=%v", stored, err)
			}
		}
	}
}

func Test0152P2AuthorizationWakeDoesNotReuseReviewTask(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	ctx := context.Background()
	const sourceMessageID = "user-msg-1"
	review := fixture.module.tools.Execute(ctx, pucktools.Call{AssistantID: fixture.id, SourceMessageID: sourceMessageID, Tool: "start_task", Arguments: mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "review PR 27", "prompt": "Review PR 27 without changing repository state", "riskTags": []string{}})})
	if !review.Success || len(fixture.bridge.callsTo("thread.bootstrap")) != 1 {
		t.Fatalf("review=%+v", review)
	}
	id, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	if err == nil {
		t.Fatal("repository authorization did not require a card")
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	fixture.module.setBrainReadyForTest(true)
	fixture.module.pumpAssistant(ctx, fixture.id)
	if len(fixture.bridge.callsTo("puck.brain.turn.start")) != 1 {
		t.Fatal("authorization wake did not start a brain turn")
	}
	mergeSource := fixture.module.sourceMessageID(ctx, fixture.id)
	if mergeSource != "authorization:"+id+":approve_once" {
		t.Fatalf("authorization source=%q", mergeSource)
	}
	result := fixture.module.tools.Execute(ctx, pucktools.Call{AssistantID: fixture.id, SourceMessageID: mergeSource, Tool: "start_task", Arguments: mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "merge approved PR 27", "prompt": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA, "repoAuthorization": id, "riskTags": []string{}})})
	if !result.Success || len(fixture.bridge.callsTo("thread.bootstrap"))+len(fixture.bridge.callsTo("turn.start")) != 2 {
		t.Fatalf("merge=%+v bootstrap=%d turn=%d", result, len(fixture.bridge.callsTo("thread.bootstrap")), len(fixture.bridge.callsTo("turn.start")))
	}
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, id)
	if err != nil || stored.Status != "used" {
		t.Fatalf("authorization=%+v err=%v", stored, err)
	}
	repeated := fixture.module.tools.Execute(ctx, pucktools.Call{AssistantID: fixture.id, SourceMessageID: mergeSource, Tool: "start_task", Arguments: mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "merge approved PR 27", "prompt": "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA, "repoAuthorization": id, "riskTags": []string{}})})
	if repeated.Code != "AUTHORIZATION_USED" || len(fixture.bridge.callsTo("thread.bootstrap"))+len(fixture.bridge.callsTo("turn.start")) != 2 {
		t.Fatalf("replay=%+v bootstrap=%d turn=%d", repeated, len(fixture.bridge.callsTo("thread.bootstrap")), len(fixture.bridge.callsTo("turn.start")))
	}
}

func Test0152P2GroupAuthorizationWakeUsesIndependentSourceAndFrozenOrigin(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	assistant, err := module.store.Assistant(ctx, group.Members[0].AssistantID)
	if err != nil {
		t.Fatal(err)
	}
	const authorizationSource = "authorization:auth-group-review:approve_once"
	sendGroupFixture(t, module, group.ID, "group-message", "@Lauren")
	module.setPending(assistant, "authorization-turn", "group-message", "authorization-response", module.now(), false, group.ID)
	module.pendingMu.Lock()
	pending := module.pending[assistant.ID]
	pending.chainKey = "group:frozen"
	pending.wake = BrainWake{TaskKey: authorizationSource}
	module.pending[assistant.ID] = pending
	module.pendingMu.Unlock()
	if source := module.sourceMessageID(ctx, assistant.ID); source != authorizationSource {
		t.Fatalf("authorization source=%q", source)
	}
	backend := toolBackend{module: module}
	if source := backend.TaskSource(assistant.ID, authorizationSource); source != "group" {
		t.Fatalf("authorization task source=%q", source)
	}
	task := pucktools.Task{ID: "merge-after-review", AssistantID: assistant.ID, Source: "group", SourceMessageID: authorizationSource, Status: "running"}
	if err := backend.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	reused, err := backend.TaskBySourceMessage(ctx, assistant.ID, authorizationSource)
	if err != nil || reused.ID != task.ID || reused.Source != "group" {
		t.Fatalf("reused task=%+v err=%v", reused, err)
	}
	var groupID, messageID, chainKey string
	if err := module.store.db.QueryRow(`SELECT group_id,message_id,chain_key FROM task_group_context WHERE task_id=?`, task.ID).Scan(&groupID, &messageID, &chainKey); err != nil {
		t.Fatal(err)
	}
	if groupID != group.ID || messageID != "group-message" || chainKey != "group:frozen" {
		t.Fatalf("task group origin=%q %q %q", groupID, messageID, chainKey)
	}
}

func Test0152P2AuthorizationFromWakeRetainsFrozenGroupContext(t *testing.T) {
	for _, issuedByRule := range []bool{false, true} {
		t.Run(fmt.Sprintf("rule_%t", issuedByRule), func(t *testing.T) {
			module, _, group := groupFixture(t)
			ctx := context.Background()
			assistant, err := module.store.Assistant(ctx, group.Members[0].AssistantID)
			if err != nil {
				t.Fatal(err)
			}
			module.setPending(assistant, "authorization-turn", "original-group-message", "authorization-response", module.now(), false, group.ID)
			module.pendingMu.Lock()
			pending := module.pending[assistant.ID]
			pending.chainKey = "group:frozen"
			pending.wake = BrainWake{TaskKey: "authorization:previous-approval:approve_once"}
			module.pending[assistant.ID] = pending
			module.pendingMu.Unlock()
			if issuedByRule {
				if _, err := module.store.UpsertAuthorizationRule(ctx, AuthorizationRule{AssistantID: assistant.ID, ActionType: "repo:create_tag", Repo: "owner/repo"}); err != nil {
					t.Fatal(err)
				}
			}
			sourceID := module.sourceMessageID(ctx, assistant.ID)
			id, err := (toolBackend{module: module}).Authorize(ctx, assistant.ID, pucktools.Action{Tool: "request_authorization", SourceMessageID: sourceID, Arguments: mustJSON(map[string]any{"action": "create_tag", "reason": "fixture", "repo": "owner/repo", "tag": "v1", "target": fixtureSHA})})
			if issuedByRule && err != nil || !issuedByRule && !errors.Is(err, pucktools.ErrAuthorizationRequired) {
				t.Fatalf("authorization result=%v", err)
			}
			auth, err := module.store.Authorization(ctx, assistant.ID, id)
			if err != nil {
				t.Fatal(err)
			}
			if auth.SourceMessageID != pending.wake.TaskKey || auth.GroupID != group.ID || auth.ChainKey != "group:frozen" || auth.GroupMessageID != "original-group-message" {
				t.Fatal("authorization from an authorization wake lost its original group and chain")
			}
		})
	}
}

func Test0152P2B7ApprovalDoesNotReclaimOriginal(t *testing.T) {
	for _, originalUsed := range []bool{false, true} {
		t.Run(fmt.Sprintf("original_used_%t", originalUsed), func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			original := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-original")
			if originalUsed {
				if err := fixture.module.store.ClaimAuthorization(context.Background(), fixture.id, original.ID, RepoObject{ActionType: original.ActionType, Repo: original.Repo, PullRequest: 27, HeadSHA: fixtureSHA}, "claim-original", "start_task"); err != nil {
					t.Fatal(err)
				}
			}
			frozenArguments := mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "g", "prompt": "gh pr merge 27 -R owner/other --squash --match-head-commit " + fixtureSHA, "repoAuthorization": original.ID})
			var result pucktools.ToolResult
			if originalUsed {
				frozen := FrozenAction{Tool: "start_task", SourceMessageID: "frozen-replay", ActionType: "start_task", DeviceID: "exec-a", CWD: "/work", Arguments: frozenArguments, B7: true}
				auth, err := NewAuthorizationService(fixture.module.store).Request(context.Background(), fixture.id, frozen, []string{"B7"}, authorizationPendingTTL)
				if err != nil {
					t.Fatal(err)
				}
				if err := fixture.module.store.UpsertMessage(context.Background(), Message{ID: "authorization-card:" + auth.ID, AssistantID: fixture.id, Role: "assistant", Kind: "authorization", CardJSON: `{"cardState":"pending","b7":true}`}); err != nil {
					t.Fatal(err)
				}
				result.AuthorizationID = auth.ID
			} else {
				result = fixture.execute(t, "start_task", frozenArguments)
			}
			if result.AuthorizationID == "" {
				t.Fatalf("missing B7 card: %+v", result)
			}
			if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": result.AuthorizationID, "decision": "approve_once"})); err != nil {
				t.Fatal(err)
			}
			stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, original.ID)
			if originalUsed && stored.Status != "used" || !originalUsed && stored.Status != "approved" {
				t.Fatalf("original authorization changed: %s", stored.Status)
			}
			b7, _ := fixture.module.store.Authorization(context.Background(), fixture.id, result.AuthorizationID)
			if !b7.B7 || b7.Kind != "execution" || b7.Status != "used" || len(fixture.bridge.callsTo("thread.bootstrap")) != 1 {
				t.Fatalf("b7=%+v forwards=%d", b7, len(fixture.bridge.callsTo("thread.bootstrap")))
			}
		})
	}
}

func Test0152P2CrossAuthorizationReuse(t *testing.T) {
	for _, test := range []struct {
		name, repo string
		pr         int
		bot        string
	}{{"pr", "owner/repo", 28, ""}, {"repo", "owner/other", 27, ""}, {"bot", "owner/repo", 27, "assistant-b"}} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			auth := approvedRepoAuthorization(t, fixture.module.store, &now, randomID("auth"))
			assistant := fixture.id
			if test.bot != "" {
				if err := fixture.module.store.CreateAssistant(context.Background(), Assistant{ID: test.bot, Name: test.bot, BrainDeviceID: "brain-a", BrainCWD: "agent-managed", ToolsetVersion: 15, Status: "ready", Policy: `{"permissionMode":"full"}`}); err != nil {
					t.Fatal(err)
				}
				assistant = test.bot
			}
			prompt := fmt.Sprintf("gh pr merge %d -R %s --squash --match-head-commit %s", test.pr, test.repo, fixtureSHA)
			result := fixture.module.tools.Execute(context.Background(), pucktools.Call{AssistantID: assistant, Tool: "start_task", Arguments: mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "g", "prompt": prompt, "repoAuthorization": auth.ID})})
			if result.Code != "AUTHORIZATION_REQUIRED" || result.AuthorizationID == "" {
				t.Fatalf("cross reuse=%+v", result)
			}
		})
	}
}

func Test0152P2GuardSkipsDeviceDirRules(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	if _, err := fixture.module.store.UpsertAuthorizationRule(context.Background(), AuthorizationRule{AssistantID: fixture.id, ActionType: "start_task", DeviceID: "exec-a", CWD: "/work"}); err != nil {
		t.Fatal(err)
	}
	result := fixture.startMerge("")
	if result.Code != "AUTHORIZATION_REQUIRED" {
		t.Fatalf("device rule bypassed B7: %+v", result)
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": result.AuthorizationID, "decision": "approve_always"})); err == nil || err.Error() != "AUTHORIZATION_SCOPE_INVALID" {
		t.Fatalf("B7 approve_always=%v", err)
	}
}

func Test0152P2FrozenArgumentsKeepRepoAuthorization(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	now := fixture.clock.Now()
	auth := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-frozen")
	result := fixture.execute(t, "start_task", mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "g", "prompt": "gh release create v1 -R owner/repo --target " + fixtureSHA, "repoAuthorization": auth.ID}))
	if result.AuthorizationID == "" {
		t.Fatalf("no B7 card: %+v", result)
	}
	stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, result.AuthorizationID)
	var action FrozenAction
	if err := json.Unmarshal([]byte(stored.ActionJSON), &action); err != nil || !strings.Contains(string(action.Arguments), "repoAuthorization") {
		t.Fatalf("frozen=%s err=%v", action.Arguments, err)
	}
}

func Test0152P2ReleaseCreateCardCopyAndAttachments(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	for _, test := range []struct {
		name, prompt string
		rejectOnly   bool
	}{
		{"publish", "gh release create v1 -R owner/repo --target " + fixtureSHA, false},
		{"attachment", "gh release create v1 -R owner/repo --target " + fixtureSHA + " --attach asset.zip", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := fixture.execute(t, "start_task", mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "g", "prompt": test.prompt}))
			if result.AuthorizationID == "" {
				t.Fatalf("missing card: %+v", result)
			}
			stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, result.AuthorizationID)
			if stored.RejectOnly != test.rejectOnly || !strings.Contains(stored.ActionJSON, "发布正式 release") {
				t.Fatalf("card=%+v", stored)
			}
		})
	}
}

func Test0152P2AuthorizationFreezesGroupContext(t *testing.T) {
	module, _, group := groupFixture(t)
	assistant, _ := module.store.Assistant(context.Background(), group.Members[0].AssistantID)
	module.setPending(assistant, "group-turn", "group-message", "group-response", module.now(), false, group.ID)
	module.pendingMu.Lock()
	pending := module.pending[assistant.ID]
	pending.chainKey = "group:source"
	module.pending[assistant.ID] = pending
	module.pendingMu.Unlock()
	id, err := (toolBackend{module: module}).Authorize(context.Background(), assistant.ID, pucktools.Action{Tool: "request_authorization", SourceMessageID: "group-message", Arguments: json.RawMessage(`{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"` + fixtureSHA + `"}`)})
	if !errors.Is(err, pucktools.ErrAuthorizationRequired) {
		t.Fatal(err)
	}
	auth, _ := module.store.Authorization(context.Background(), assistant.ID, id)
	if auth.GroupID != group.ID || auth.ChainKey != "group:source" || auth.GroupMessageID != "group-message" {
		t.Fatalf("frozen group=%+v", auth)
	}
	module.clearPending(assistant.ID)
	assistant.ToolsetVersion = 15
	module.setPending(assistant, "next-group-turn", "next-group-message", "next-group-response", module.now(), false, group.ID)
	module.pendingMu.Lock()
	pending = module.pending[assistant.ID]
	pending.chainKey = "group:source"
	module.pending[assistant.ID] = pending
	module.pendingMu.Unlock()
	result := module.tools.Execute(context.Background(), pucktools.Call{AssistantID: assistant.ID, SourceMessageID: "next-group-message", Tool: "request_authorization", Arguments: json.RawMessage(`{"action":"create_tag","reason":"fixture","repo":"owner/repo","tag":"v1","target":"` + fixtureSHA + `"}`)})
	if result.AuthorizationID == "" {
		t.Fatalf("tool request lost group context: %+v", result)
	}
	auth, _ = module.store.Authorization(context.Background(), assistant.ID, result.AuthorizationID)
	if auth.GroupID != group.ID || auth.ChainKey != "group:source" || auth.GroupMessageID != "next-group-message" {
		t.Fatalf("tool frozen group=%+v", auth)
	}
}

func Test0152P2AuthorizationWakeOnStoppedChain(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	assistantID := group.Members[0].AssistantID
	module.clearPending(assistantID)
	if suspended, err := module.store.groupTaskWakeSuspended(ctx, BrainWake{AssistantID: assistantID, TaskKey: "authorization:auth:approve_once"}); err != nil || suspended {
		t.Fatalf("authorization suspended=%t err=%v", suspended, err)
	}
	if _, err := module.store.db.Exec(`INSERT INTO group_relay_chains(id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,created_at,updated_at) VALUES('chain','group-fixture','group:source',2,1,6,'stopped','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	before := budgetScalar(t, module, `SELECT COUNT(*) FROM group_relay_chains`)
	beforeMessages := budgetScalar(t, module, `SELECT COUNT(*) FROM group_messages`)
	assistant, _ := module.store.Assistant(ctx, assistantID)
	module.setPending(assistant, "authorization-turn", "group-message", "authorization-response", module.now(), false, group.ID)
	module.pendingMu.Lock()
	pending := module.pending[assistantID]
	pending.chainKey = "group:source"
	pending.wake = BrainWake{TaskKey: "authorization:auth:approve_once"}
	module.pending[assistantID] = pending
	module.pendingMu.Unlock()
	result := module.tools.Execute(ctx, pucktools.Call{AssistantID: assistantID, Tool: "post_group", Arguments: mustJSON(map[string]any{"groupId": group.ID, "text": "@" + group.Members[1].AssistantID + " fixture", "output": "verdict"})})
	if !result.Success {
		t.Fatal(result.Code)
	}
	if after := budgetScalar(t, module, `SELECT COUNT(*) FROM group_relay_chains`); after != before {
		t.Fatalf("chains=%d want=%d", after, before)
	}
	if after := budgetScalar(t, module, `SELECT COUNT(*) FROM group_messages`); after != beforeMessages+1 {
		t.Fatal("stopped chain did not retain the posted message")
	}
	var hops, idle, wakes int
	if err := module.store.db.QueryRow(`SELECT hop_count,idle_hops FROM group_relay_chains WHERE id='chain'`).Scan(&hops, &idle); err != nil || hops != 2 || idle != 1 {
		t.Fatalf("hops=%d idle=%d err=%v", hops, idle, err)
	}
	if err := module.store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE task_key LIKE 'group:%'`).Scan(&wakes); err != nil || wakes != 0 {
		t.Fatalf("mention wakes=%d err=%v", wakes, err)
	}
	module.clearPending(assistantID)
	auth := Authorization{ID: "auth-stopped-delivery", AssistantID: assistantID, ActionJSON: `{"tool":"request_authorization"}`, ActionHash: "hash", RulesHit: "[]", Status: "approved", Kind: "decision", IssuedBy: "card", Decision: "approve_once", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA, GroupID: group.ID, ChainKey: "group:source", GroupMessageID: "group-message", ExpiresAt: module.now().Add(time.Hour), ExpiresAtMS: module.now().Add(time.Hour).UnixMilli()}
	if err := module.store.InsertAuthorization(ctx, auth); err != nil {
		t.Fatal(err)
	}
	wake := BrainWake{ID: "wake-stopped-delivery", AssistantID: assistantID, TaskKey: "authorization:" + auth.ID + ":approve_once", DedupeKey: "authorization:" + auth.ID + ":approve_once", Status: "approve_once", NotBefore: module.now(), CreatedAt: module.now()}
	if err := module.store.UpsertBrainWake(ctx, wake); err != nil {
		t.Fatal(err)
	}
	module.setBrainReadyForTest(true)
	_ = module.store.DeleteBrainWake(ctx, "wake-stopped-delivery")
	if err := module.store.UpsertBrainWake(ctx, wake); err != nil {
		t.Fatal(err)
	}
	module.pumpAssistant(ctx, assistantID)
	var authorizationStarts int
	for _, params := range bridge.callsTo("puck.brain.turn.start") {
		if strings.Contains(params, "kind=authorization") {
			authorizationStarts++
		}
	}
	if authorizationStarts != 1 {
		t.Fatalf("authorization delivery on stopped chain=%d", authorizationStarts)
	}
}

func Test0152P2AuthorizationWakeDoesNotJoinUnrelatedChain(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	assistant, _ := module.store.Assistant(ctx, group.Members[0].AssistantID)
	module.clearPending(assistant.ID)
	for _, chain := range []struct{ key, status string }{{"group:frozen", "stopped"}, {"group:unrelated", "active"}} {
		if _, err := module.store.db.Exec(`INSERT INTO group_relay_chains(id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,created_at,updated_at) VALUES(?,?,?,2,1,6,?,?,?)`, chain.key, group.ID, chain.key, chain.status, nowText(module.now()), nowText(module.now())); err != nil {
			t.Fatal(err)
		}
	}
	auth := Authorization{ID: "auth-frozen-chain", AssistantID: assistant.ID, ActionJSON: `{"tool":"request_authorization"}`, ActionHash: "hash", RulesHit: "[]", Status: "rejected", Kind: "decision", IssuedBy: "card", Decision: "reject", GroupID: group.ID, ChainKey: "group:frozen", GroupMessageID: "source-message", ExpiresAt: module.now().Add(time.Hour)}
	if err := module.store.InsertAuthorization(ctx, auth); err != nil {
		t.Fatal(err)
	}
	key := "authorization:" + auth.ID + ":reject"
	if err := module.store.UpsertBrainWake(ctx, BrainWake{ID: "wake-frozen-chain", AssistantID: assistant.ID, TaskKey: key, DedupeKey: key, Status: "reject", NotBefore: module.now(), CreatedAt: module.now()}); err != nil {
		t.Fatal(err)
	}
	module.setBrainReadyForTest(true)
	module.pumpAssistant(ctx, assistant.ID)
	result := module.tools.Execute(ctx, pucktools.Call{AssistantID: assistant.ID, Tool: "post_group", Arguments: json.RawMessage(`{"groupId":"group-fixture","text":"fixture","output":"verdict"}`)})
	if !result.Success || result.Data["chainKey"] != "group:frozen" {
		t.Fatalf("post joined unrelated chain: %+v", result)
	}
	var hops, idle int
	if err := module.store.db.QueryRow(`SELECT hop_count,idle_hops FROM group_relay_chains WHERE chain_key='group:unrelated'`).Scan(&hops, &idle); err != nil || hops != 2 || idle != 1 {
		t.Fatal("authorization wake changed the unrelated chain budget")
	}
	if count := budgetScalar(t, module, `SELECT COUNT(*) FROM group_relay_chains`); count != 2 {
		t.Fatal("authorization wake created another chain")
	}
}
