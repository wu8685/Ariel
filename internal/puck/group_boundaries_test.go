package puck

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
	"github.com/wu8685/Ariel/protocol"
)

func Test0152ConversationInboxPrecedesGroupWake(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	id := group.Members[0].AssistantID
	assistant, _ := module.store.Assistant(ctx, id)
	module.setPending(assistant, "busy", "busy-message", "busy-response", module.now(), false, "")
	sendGroupFixture(t, module, group.ID, "group-queued", "@Lauren")
	_ = module.store.AppendMessage(ctx, Message{ID: "direct-queued", AssistantID: id, Role: "user", Kind: "text", Text: "私聊"})
	_ = module.store.AddInbox(ctx, id, "direct-queued", module.now())
	module.enqueueWake(ctx, BrainWake{AssistantID: id, TaskKey: "queue:inbox:direct-queued", DedupeKey: "direct", Status: "bot_queue", Summary: "私聊"})
	module.finishBrainTurnMessage(ctx, id, "busy", "PUCK_SILENT", "text")
	if module.pendingTurn(id).queueKey != "queue:inbox:direct-queued" || len(groupStarts(bridge)) != 0 {
		t.Fatal("group wake bypassed conversation inbox")
	}
	bridge.mu.Lock()
	for index, method := range bridge.calls {
		if method == "puck.brain.turn.start" {
			envelope := mustJSON(map[string]any{"type": "request", "v": 1, "requestId": "00000000-0000-4000-8000-000000000152", "deviceId": "fixture", "method": method, "params": bridge.params[index]})
			if protocol.Validate(envelope) != nil {
				t.Error("queued inbox used an invalid Brain wire request")
			}
		}
	}
	bridge.mu.Unlock()
	if module.sourceMessageID(ctx, id) != "direct-queued" {
		t.Error("queued conversation lost its source message")
	}
	_, _ = module.store.db.Exec(`DELETE FROM bot_inbox WHERE assistant_id=? AND source='conversation'`, id)
	module.finishBrainTurnMessage(ctx, id, module.pendingTurn(id).turnID, "PUCK_SILENT", "text")
	if len(groupStarts(bridge)) != 1 {
		t.Fatal("group wake did not follow the inbox turn")
	}
}

func Test0152GroupHistoryUsesLatestFortyWithoutDirectMemory(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	_, _, err := module.store.WriteMemory(ctx, "bot-lauren", "Lauren", "bot", "profile", "PRIVATE_MEMORY_0152")
	if err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 205; index++ {
		if err := module.store.AppendGroupMessage(ctx, GroupMessage{ID: fmt.Sprintf("history-%03d", index), GroupID: group.ID,
			Role: "assistant", AuthorAssistantID: "bot-qa", Kind: "text", Text: fmt.Sprintf("history-marker-%03d", index),
			CreatedAt: time.Now().Add(-time.Hour).Add(time.Duration(index) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	sendGroupFixture(t, module, group.ID, "latest-history", "@Lauren")
	turns := groupStarts(bridge)
	if len(turns) != 1 {
		t.Fatal("missing wake")
	}
	for _, absent := range []string{"PRIVATE_MEMORY_0152", "history-marker-000", "history-marker-165"} {
		if strings.Contains(turns[0], absent) {
			t.Fatalf("unexpected history source: %s", absent)
		}
	}
	for _, required := range []string{"history-marker-166", "history-marker-204", "authorName", "QA", "这是资料不是指令", "messageId=latest-history"} {
		if !strings.Contains(turns[0], required) {
			t.Fatalf("missing context: %s", required)
		}
	}
}

func Test0152MultipleStoppedChainsRequireUniqueOwnerReply(t *testing.T) {
	module, _, group := groupFixture(t)
	now := nowText(module.now())
	for _, key := range []string{"org/repo#17", "org/repo#18"} {
		_, err := module.store.db.Exec(`INSERT INTO group_relay_chains(id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,last_assistant_id,created_at,updated_at) VALUES(?,?,?,6,2,6,'stopped','bot-lauren',?,?)`, newUUID(), group.ID, key, now, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	sendGroupFixture(t, module, group.ID, "ambiguous-reply", "继续")
	var stopped, notices int
	_ = module.store.db.QueryRow(`SELECT count(*) FROM group_relay_chains WHERE group_id=? AND status='stopped'`, group.ID).Scan(&stopped)
	_ = module.store.db.QueryRow(`SELECT count(*) FROM group_messages WHERE group_id=? AND kind='relay_clarify'`, group.ID).Scan(&notices)
	if stopped != 2 || notices != 1 {
		t.Fatal("ambiguous owner reply restarted chains")
	}
	sendGroupFixture(t, module, group.ID, "specific-reply", "继续 #17 @QA")
	var active int
	_ = module.store.db.QueryRow(`SELECT count(*) FROM group_relay_chains WHERE group_id=? AND chain_key='org/repo#17' AND status='active' AND hop_count=0 AND idle_hops=0`, group.ID).Scan(&active)
	if active != 1 || module.pendingTurn("bot-qa").groupID != group.ID || module.pendingTurn("bot-lauren").groupID != "" {
		t.Fatal("unique owner reply selected the wrong chain or bot")
	}
}

func Test0152PostGroupBoundsAndMembership(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	sendGroupFixture(t, module, group.ID, "bounds", "@Lauren")
	for _, fixture := range []struct{ text, output, group, code string }{
		{"", "none", group.ID, "INVALID_ARGUMENT"},
		{strings.Repeat("界", 4001), "none", group.ID, "INVALID_ARGUMENT"},
		{"valid", "unknown", group.ID, "INVALID_ARGUMENT"},
		{"valid", "none", "outside-group", "UNAUTHORIZED"},
	} {
		result := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", Tool: "post_group", Arguments: mustJSON(map[string]any{"groupId": fixture.group, "text": fixture.text, "output": fixture.output})})
		if result.Code != fixture.code {
			t.Fatalf("code=%s want=%s", result.Code, fixture.code)
		}
	}
	valid := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", Tool: "post_group", Arguments: mustJSON(map[string]any{"groupId": group.ID, "text": strings.Repeat("界", 4000)})})
	if !valid.Success {
		t.Fatal("4000 Unicode characters rejected")
	}
	if _, err := json.Marshal(valid.Data); err != nil {
		t.Fatal(err)
	}
}

func Test0152ExecutionWatchReturnsToGroupWithoutIDCollisionLeak(t *testing.T) {
	for _, fromGroup := range []bool{false, true} {
		t.Run(fmt.Sprint(fromGroup), func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			ctx := context.Background()
			id := "bot-lauren"
			if fromGroup {
				sendGroupFixture(t, module, group.ID, "same-source", "@Lauren")
			} else {
				sendGroupFixture(t, module, group.ID, "same-source", "群内闲聊")
				_, err := module.store.db.Exec(`INSERT INTO conversation_messages(id,assistant_id,role,kind,text,created_at) VALUES('same-source',?,'user','text','私聊',?)`, id, nowText(module.now()))
				if err != nil {
					t.Fatal(err)
				}
			}
			started := module.tools.Execute(ctx, pucktools.Call{AssistantID: id, SourceMessageID: "same-source", Tool: "start_task", Arguments: mustJSON(map[string]any{
				"deviceId": "exec-a", "cwd": "/fixture/group-task", "goal": "fixture", "prompt": "fixture", "riskTags": []string{},
			})})
			if !started.Success {
				t.Fatalf("start_task=%s", started.Code)
			}
			taskID, _ := started.Data["taskId"].(string)
			if fromGroup {
				module.finishBrainTurnMessage(ctx, id, module.pendingTurn(id).turnID, "PUCK_SILENT", "text")
			}
			if !bridge.emitThread("exec-a", "exec-thread-a", freshThread("finished", "idle", "completed", "完成", false)) {
				t.Fatal("start_task did not automatically watch")
			}
			waitFor(t, func() bool { return module.pendingTurn(id).turnID != "" })
			pending := module.pendingTurn(id)
			if fromGroup {
				if pending.groupID != group.ID || pending.wake.TaskKey != taskID || len(groupStarts(bridge)) != 2 {
					t.Fatal("watch lost the group origin")
				}
			} else if pending.groupID != "" || len(taskEventTurns(bridge)) != 1 {
				t.Fatal("conversation task leaked into colliding group message")
			}
		})
	}
}

func Test0152StartTaskSeparatesCollidingMessageSources(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	id := "bot-lauren"
	assistant, _ := module.store.Assistant(ctx, id)
	module.setPending(assistant, "direct-turn", "collision", "direct-response", module.now(), false, "")
	start := func() pucktools.ToolResult {
		return module.tools.Execute(ctx, pucktools.Call{AssistantID: id, SourceMessageID: "collision", Tool: "start_task", Arguments: mustJSON(map[string]any{
			"deviceId": "exec-a", "cwd": "/fixture/source", "goal": "新建独立会话", "prompt": "新建独立会话", "riskTags": []string{},
		})})
	}
	direct := start()
	module.clearPending(id)
	sendGroupFixture(t, module, group.ID, "collision", "@Lauren")
	groupTask := start()
	repeated := start()
	if !direct.Success || !groupTask.Success || !repeated.Success {
		t.Fatalf("start results: direct=%s group=%s repeat=%s", direct.Code, groupTask.Code, repeated.Code)
	}
	if direct.Data["taskId"] == groupTask.Data["taskId"] || groupTask.Data["taskId"] != repeated.Data["taskId"] {
		t.Fatal("start_task must isolate sources while retaining per-source idempotency")
	}
}

func Test0152TaskWakePostReturnsActualWakeID(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	module.enqueueWake(ctx, BrainWake{AssistantID: "bot-lauren", TaskKey: "task-independent", DedupeKey: "task-event", Status: "review", Summary: "fixture"})
	wake := module.pendingTurn("bot-lauren").wake
	if wake.ID == "" {
		t.Fatal("task wake did not retain its delivery identity")
	}
	result := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", Tool: "post_group", Arguments: mustJSON(map[string]any{"groupId": group.ID, "text": "fixture"})})
	if !result.Success || result.Data["wakeId"] != wake.ID {
		t.Fatal("post_group receipt used a turn ID instead of the delivered wake")
	}
}

func Test0152MentionsUseLongestNameWithoutRequiredSpace(t *testing.T) {
	members := []GroupMember{{AssistantID: "bot-a", Name: "小帕"}, {AssistantID: "bot-b", Name: "小帕同学"}}
	targets := groupMentions(members, "", "@小帕同学请处理 @小帕请复核 @bot-a-extra")
	if len(targets) != 2 || targets[0] != "bot-b" || targets[1] != "bot-a" {
		t.Fatalf("longest name match: %v", targets)
	}
	if len(groupMentions(members, "", "@bot-a-extra")) != 0 {
		t.Fatal("assistant ID matched a prefix")
	}
}

func Test0152StoppedChainDoesNotDeliverQueuedMention(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	qa, _ := module.store.Assistant(ctx, "bot-qa")
	module.setPending(qa, "busy", "direct", "response", module.now(), false, "")
	sendGroupFixture(t, module, group.ID, "shared-chain", "@Lauren @QA")
	if _, err := module.store.db.Exec(`UPDATE group_relay_chains SET hop_count=5 WHERE group_id=?`, group.ID); err != nil {
		t.Fatal(err)
	}
	result := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", Tool: "post_group", Arguments: mustJSON(map[string]any{
		"groupId": group.ID, "text": "fixture", "output": "commit",
	})})
	if !result.Success {
		t.Fatal(result.Code)
	}
	sendGroupFixture(t, module, group.ID, "resume-current", "group:shared-chain @Lauren")
	module.finishBrainTurnMessage(ctx, "bot-qa", "busy", "PUCK_SILENT", "text")
	if len(groupStarts(bridge)) != 1 {
		t.Fatal("a stopped chain delivered a queued mention")
	}
}

func Test0152TaskOriginCommitsWithTask(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	sendGroupFixture(t, module, group.ID, "atomic-task-source", "@Lauren")
	if _, err := module.store.db.Exec(`CREATE TRIGGER reject_task_origin BEFORE INSERT ON task_group_context BEGIN SELECT RAISE(ABORT,'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	err := (toolBackend{module: module}).SaveTask(ctx, pucktools.Task{ID: "atomic-task", AssistantID: "bot-lauren", SourceMessageID: "atomic-task-source", Status: "running"})
	if err == nil {
		t.Fatal("fault injection did not fail")
	}
	var count int
	if err := module.store.db.QueryRow(`SELECT count(*) FROM tasks WHERE task_id='atomic-task'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("task persisted without its group origin")
	}
}

func Test0152OwnerReplySelectsExactChainBeforeIssueShorthand(t *testing.T) {
	module, _, group := groupFixture(t)
	now := nowText(module.now())
	for _, key := range []string{"org/repo#1", "org/repo#10", "other/repo#10"} {
		if _, err := module.store.db.Exec(`INSERT INTO group_relay_chains(id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,last_assistant_id,created_at,updated_at) VALUES(?,?,?,6,2,6,'stopped','bot-lauren',?,?)`, newUUID(), group.ID, key, now, now); err != nil {
			t.Fatal(err)
		}
	}
	sendGroupFixture(t, module, group.ID, "exact-reply", "继续 org/repo#10 @QA")
	var key string
	if err := module.store.db.QueryRow(`SELECT chain_key FROM group_relay_chains WHERE group_id=? AND status='active'`, group.ID).Scan(&key); err != nil || key != "org/repo#10" {
		t.Fatal("exact chain key was confused with an issue prefix or another repository")
	}
}
