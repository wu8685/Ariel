package puck

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

func assert0152WakeChains(t *testing.T, module *Module) {
	t.Helper()
	if budgetScalar(t, module, `SELECT count(*) FROM brain_wakes w
		LEFT JOIN group_message_context g ON w.task_key='group:'||g.message_id
		LEFT JOIN group_relay_chains c ON c.group_id=g.group_id AND c.chain_key=g.chain_key
		WHERE w.task_key LIKE 'group:%' AND (g.chain_key IS NULL OR g.chain_key='' OR c.id IS NULL)`) != 0 {
		t.Fatal("queued group wake has no chain")
	}
	for _, id := range []string{"bot-lauren", "bot-qa", "bot-long"} {
		if pending := module.pendingTurn(id); pending.groupID != "" && pending.chainKey == "" {
			t.Fatal("delivered group wake has no chain")
		}
	}
}

func Test0152QACanonicalChainBudget(t *testing.T) {
	for _, source := range []string{"group", "group_task", "conversation", "conversation_task"} {
		for _, output := range []string{"none", "verdict"} {
			for _, active := range []int{0, 1, 2} {
				t.Run(fmt.Sprintf("%s/%s/active=%d", source, output, active), func(t *testing.T) {
					module, bridge, group := groupFixture(t)
					ctx := t.Context()
					for index := 0; index < active; index++ {
						seedBudgetStoppedChain(t, module, group.ID, fmt.Sprintf("existing-%d", index))
					}
					if _, err := module.store.db.Exec(`UPDATE group_relay_chains SET status='active',hop_count=0,idle_hops=0`); err != nil {
						t.Fatal(err)
					}
					key := ""
					switch source {
					case "group", "group_task":
						sendGroupFixture(t, module, group.ID, "canonical-seed", "@Lauren")
						key = "group:canonical-seed"
						if source == "group_task" {
							err := module.store.saveTaskOrigin(ctx, Task{ID: "origin-task", AssistantID: "bot-lauren", Source: "group", SourceMessageID: "canonical-seed", Status: "review"}, group.ID, key)
							if err != nil {
								t.Fatal(err)
							}
							budgetFinish(t, module, "bot-lauren")
							module.enqueueWake(ctx, BrainWake{AssistantID: "bot-lauren", TaskKey: "origin-task", DedupeKey: "finished", Status: "review"})
						}
					case "conversation":
						assistant, _ := module.store.Assistant(ctx, "bot-lauren")
						module.setPending(assistant, "direct-turn", "direct-source", "direct-response", module.now(), false, "")
					case "conversation_task":
						if err := module.store.saveTaskOrigin(ctx, Task{ID: "direct-task", AssistantID: "bot-lauren", Source: "conversation", Status: "review"}, "", ""); err != nil {
							t.Fatal(err)
						}
						module.enqueueWake(ctx, BrainWake{AssistantID: "bot-lauren", TaskKey: "direct-task", DedupeKey: "finished", Status: "review"})
					}
					initialStarts := len(groupStarts(bridge))
					limit := 6
					if output == "none" {
						limit = 2
					}
					for hop := 1; hop <= limit; hop++ {
						author, target := "bot-lauren", "@QA"
						if hop%2 == 0 {
							author, target = "bot-qa", "@Lauren"
						}
						if module.pendingTurn(author).turnID == "" {
							t.Fatalf("hop=%d not delivered", hop)
						}
						inputKey := ""
						if source == "group" || source == "group_task" || hop > 1 {
							inputKey = fmt.Sprintf("probe/repo#%d", 99+hop)
						}
						message := budgetPost(t, module, group.ID, author, inputKey, target, output)
						if key == "" {
							key = "group:" + message
							if active == 1 {
								key = "existing-0"
							}
						}
						chain := budgetChain(t, module, group.ID, key)
						wantStatus, wantIdle := "active", 0
						if output == "none" {
							wantIdle = hop
						}
						if hop == limit {
							wantStatus = "stopped"
						}
						if chain.Hops != hop || chain.Idle != wantIdle || chain.Status != wantStatus || chain.LastMessageID != message {
							t.Fatalf("hop=%d got hops=%d idle=%d status=%s", hop, chain.Hops, chain.Idle, chain.Status)
						}
						assert0152WakeChains(t, module)
						budgetFinish(t, module, author)
					}
					wantChains := active + 1
					if active == 1 && (source == "conversation" || source == "conversation_task") {
						wantChains = active
					}
					chains := budgetScalar(t, module, `SELECT count(*) FROM group_relay_chains`)
					if chains != wantChains || len(groupStarts(bridge)) != initialStarts+limit-1 {
						t.Fatalf("chains=%d want=%d groupStarts=%d", chains, wantChains, len(groupStarts(bridge)))
					}
					budgetNotice(t, module, group.ID, "relay_stopped", 1)
					before := budgetChain(t, module, group.ID, key)
					assistant, _ := module.store.Assistant(ctx, "bot-lauren")
					module.setPending(assistant, "late-group-turn", before.LastMessageID, "late-response", module.now(), false, group.ID)
					module.pendingMu.Lock()
					pending := module.pending[assistant.ID]
					pending.chainKey = key
					module.pending[assistant.ID] = pending
					module.pendingMu.Unlock()
					budgetPost(t, module, group.ID, assistant.ID, "fresh-key-after-stop", "@QA", "verdict")
					budgetFinish(t, module, assistant.ID)
					module.pumpAll(ctx)
					if budgetChain(t, module, group.ID, key) != before ||
						budgetScalar(t, module, `SELECT count(*) FROM group_relay_chains`) != wantChains ||
						budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 ||
						budgetScalar(t, module, `SELECT count(*) FROM bot_inbox WHERE source='group'`) != 0 ||
						len(groupStarts(bridge)) != initialStarts+limit-1 {
						t.Fatal("rotating key after stop bypassed the inherited budget")
					}
					budgetNotice(t, module, group.ID, "relay_stopped", 1)
					t.Logf("hops=%d chains=%d stoppedNotices=1", limit, chains)
				})
			}
		}
	}
}

func Test0152QAEveryQueuedGroupWakeHasChain(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := t.Context()
	for _, id := range []string{"bot-lauren", "bot-qa"} {
		assistant, _ := module.store.Assistant(ctx, id)
		module.setPending(assistant, "busy-"+id, "source-"+id, "response-"+id, module.now(), false, "")
	}
	message := budgetPost(t, module, group.ID, "bot-lauren", "", "@QA", "none")
	if budgetScalar(t, module, `SELECT count(*) FROM brain_wakes WHERE task_key=?`, "group:"+message) != 1 {
		t.Fatal("valid mention was not enqueued")
	}
	assert0152WakeChains(t, module)
}

func Test0152QASelfMentionDoesNotEnqueue(t *testing.T) {
	module, bridge, group := groupFixture(t)
	assistant, _ := module.store.Assistant(t.Context(), "bot-lauren")
	module.setPending(assistant, "self-turn", "self-source", "self-response", module.now(), false, "")
	message := budgetPost(t, module, group.ID, assistant.ID, "", "@Lauren @bot-lauren @Lauren", "none")
	if budgetScalar(t, module, `SELECT count(*) FROM bot_inbox`) != 0 ||
		budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 || len(groupStarts(bridge)) != 0 ||
		budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE id=?`, message) != 1 {
		t.Fatal("self mention enqueued an inbox or brain wake")
	}
}

func Test0152QAWakeGroupMismatch(t *testing.T) {
	for _, source := range []string{"group", "group_task", "conversation_task", "conversation"} {
		t.Run(source, func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			ctx := t.Context()
			other := group
			other.ID = "other-group"
			if err := module.store.CreateGroup(ctx, other); err != nil {
				t.Fatal(err)
			}
			post := func(groupID string) pucktools.ToolResult {
				return module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", Tool: "post_group", Arguments: mustJSON(map[string]any{"groupId": groupID, "text": "@QA", "output": "verdict"})})
			}
			switch source {
			case "group", "group_task":
				sendGroupFixture(t, module, group.ID, "mismatch-seed", "@Lauren")
				if source == "group_task" {
					if err := module.store.saveTaskOrigin(ctx, Task{ID: "group-result", AssistantID: "bot-lauren", Source: "group", SourceMessageID: "mismatch-seed", Status: "review"}, group.ID, "group:mismatch-seed"); err != nil {
						t.Fatal(err)
					}
					budgetFinish(t, module, "bot-lauren")
					module.enqueueWake(ctx, BrainWake{AssistantID: "bot-lauren", TaskKey: "group-result", DedupeKey: "done", Status: "review"})
				}
				if result := post(other.ID); result.Success || result.Code != "WAKE_GROUP_MISMATCH" {
					t.Fatalf("first cross-group post success=%t code=%s", result.Success, result.Code)
				}
			case "conversation_task":
				module.enqueueWake(ctx, BrainWake{AssistantID: "bot-lauren", TaskKey: "direct-result", DedupeKey: "done", Status: "review"})
			case "conversation":
				assistant, _ := module.store.Assistant(ctx, "bot-lauren")
				module.setPending(assistant, "direct-turn", "direct-source", "direct-response", module.now(), false, "")
			}
			first := post(group.ID)
			if !first.Success {
				t.Fatal(first.Code)
			}
			before := len(groupStarts(bridge))
			second := post(other.ID)
			if source == "conversation" {
				if !second.Success || second.Data["groupId"] != other.ID || second.Data["messageId"] == first.Data["messageId"] {
					t.Fatal("ordinary conversation cannot post independently to two groups")
				}
				again := post(other.ID)
				if !again.Success || again.Data["messageId"] != second.Data["messageId"] ||
					budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE group_id=?`, other.ID) != 1 {
					t.Fatal("conversation retry lost per-group idempotency")
				}
			} else if second.Success || second.Code != "WAKE_GROUP_MISMATCH" ||
				budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE group_id=?`, other.ID) != 0 ||
				budgetScalar(t, module, `SELECT count(*) FROM bot_inbox WHERE group_id=?`, other.ID) != 0 ||
				budgetScalar(t, module, `SELECT count(*) FROM group_posts`) != 1 || len(groupStarts(bridge)) != before {
				t.Fatalf("cross-group post was not rejected atomically: code=%s", second.Code)
			}
			again := post(group.ID)
			if !again.Success || again.Data["messageId"] != first.Data["messageId"] {
				t.Fatal("cross-group rejection damaged original receipt")
			}
		})
	}
}

func Test0152QATaskResultSuspendedUntilResume(t *testing.T) {
	for _, completion := range []string{"before_stop", "while_stopped"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", completion, restart), func(t *testing.T) {
				module, bridge, group := groupFixture(t)
				ctx := t.Context()
				sendGroupFixture(t, module, group.ID, "result-seed", "@Lauren")
				result := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", SourceMessageID: "result-seed", Tool: "start_task", Arguments: mustJSON(map[string]any{
					"deviceId": "exec-a", "cwd": "/fixture/result", "goal": "fixture", "prompt": "fixture", "riskTags": []string{},
				})})
				if !result.Success {
					t.Fatal(result.Code)
				}
				taskID := result.Data["taskId"].(string)
				complete := func() {
					module.applyThreadSnapshot(ctx, "bot-lauren", "exec-a", "exec-thread-a", taskID, false, freshThread("finished", "idle", "completed", "fixture", false))
				}
				var before BrainWake
				if completion == "before_stop" {
					complete()
					var err error
					before, err = module.store.BrainWakeByTask(ctx, "bot-lauren", taskID)
					if err != nil {
						t.Fatal(err)
					}
				}
				if _, err := module.store.db.Exec(`UPDATE group_relay_chains SET hop_count=5 WHERE group_id=?`, group.ID); err != nil {
					t.Fatal(err)
				}
				budgetPost(t, module, group.ID, "bot-lauren", "", "@QA", "verdict")
				budgetFinish(t, module, "bot-lauren")
				if completion == "while_stopped" {
					complete()
					var err error
					before, err = module.store.BrainWakeByTask(ctx, "bot-lauren", taskID)
					if err != nil {
						t.Fatalf("completed task result lost while stopped: %v", err)
					}
				}
				assertSuspended := func() {
					t.Helper()
					after, err := module.store.BrainWakeByTask(ctx, "bot-lauren", taskID)
					if err != nil || before != after || module.pendingTurn("bot-lauren").turnID != "" ||
						budgetScalar(t, module, `SELECT count(*) FROM wake_log WHERE task_key=?`, taskID) != 0 {
						t.Fatal("stopped task result was lost, changed or delivered")
					}
					module.wakeMu.Lock()
					armed := module.wakeTimer != nil
					module.wakeMu.Unlock()
					if armed {
						t.Fatal("suspended result armed an immediate timer")
					}
				}
				module.pumpAll(ctx)
				assertSuspended()
				if restart {
					var path string
					if err := module.store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
						t.Fatal(err)
					}
					if err := module.Close(); err != nil {
						t.Fatal(err)
					}
					var err error
					module, err = NewModule(filepath.Dir(path), bridge)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { module.Close() })
					module.reconcileDevice(ctx, "brain-a")
					assertSuspended()
				}
				sendGroupFixture(t, module, group.ID, "unrelated-seed", "@Lauren")
				if module.pendingTurn("bot-lauren").wake.TaskKey != "group:unrelated-seed" {
					t.Fatal("suspended result blocked an unrelated group wake")
				}
				budgetFinish(t, module, "bot-lauren")
				assertSuspended()
				sendGroupFixture(t, module, group.ID, "result-resume", "group:result-seed @QA")
				waitFor(t, func() bool { return module.pendingTurn("bot-lauren").wake.TaskKey == taskID })
				pending := module.pendingTurn("bot-lauren")
				if pending.wake.ID != before.ID || pending.chainKey != "group:result-seed" || pending.groupID != group.ID {
					t.Fatal("resumed result lost its identity or origin")
				}
				budgetFinish(t, module, "bot-lauren")
				complete()
				module.pumpAll(ctx)
				module.reconcileDevice(ctx, "brain-a")
				if budgetScalar(t, module, `SELECT count(*) FROM brain_wakes WHERE task_key=?`, taskID) != 0 ||
					budgetScalar(t, module, `SELECT count(*) FROM wake_log WHERE task_key=?`, taskID) != 1 {
					t.Fatal("resumed result was lost or delivered more than once")
				}
			})
		}
	}
}

func Test0152QASuspendedResultRetainsFutureDeadline(t *testing.T) {
	clock := &fixtureWakeClock{at: time.Now().Add(time.Hour)}
	module, _, group := groupFixtureWithClock(t, clock)
	ctx := t.Context()
	seedBudgetStoppedChain(t, module, group.ID, "future-result")
	sendGroupFixture(t, module, group.ID, "future-origin", "fixture")
	if err := module.store.saveTaskOrigin(ctx, Task{ID: "future-task", AssistantID: "bot-lauren", Source: "group", SourceMessageID: "future-origin", Status: "review"}, group.ID, "future-result"); err != nil {
		t.Fatal(err)
	}
	deadline := clock.Now().Add(time.Minute)
	wake := BrainWake{ID: "future-wake", AssistantID: "bot-lauren", TaskKey: "future-task", DedupeKey: "done", Status: "review", CreatedAt: clock.Now(), NotBefore: deadline}
	if err := module.store.UpsertBrainWake(ctx, wake); err != nil {
		t.Fatal(err)
	}
	module.pumpAssistant(ctx, "bot-lauren")
	sendGroupFixture(t, module, group.ID, "future-resume", "future-result @QA")
	if module.pendingTurn("bot-lauren").turnID != "" {
		t.Fatal("resume bypassed the result deadline")
	}
	clock.advance(deadline)
	waitFor(t, func() bool { return module.pendingTurn("bot-lauren").wake.ID == wake.ID })
	budgetFinish(t, module, "bot-lauren")
	clock.advance(deadline.Add(time.Minute))
	if budgetScalar(t, module, `SELECT count(*) FROM wake_log WHERE task_key=?`, wake.TaskKey) != 1 {
		t.Fatal("future result was not delivered exactly once")
	}
}
