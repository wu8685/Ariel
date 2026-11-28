package puck

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

func budgetScalar(t *testing.T, module *Module, query string, args ...any) int {
	t.Helper()
	var value int
	if err := module.store.db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func budgetChain(t *testing.T, module *Module, groupID, key string) relayChain {
	t.Helper()
	var chain relayChain
	err := module.store.db.QueryRow(`SELECT id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,last_message_id,last_assistant_id,last_output
		FROM group_relay_chains WHERE group_id=? AND chain_key=?`, groupID, key).
		Scan(&chain.ID, &chain.GroupID, &chain.Key, &chain.Hops, &chain.Idle, &chain.Cap, &chain.Status, &chain.LastMessageID, &chain.LastAssistantID, &chain.LastOutput)
	if err != nil {
		t.Fatal(err)
	}
	return chain
}

func budgetNotice(t *testing.T, module *Module, groupID, kind string, want int) {
	t.Helper()
	rows, err := module.store.db.Query(`SELECT text FROM group_messages WHERE group_id=? AND kind=?`, groupID, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		if strings.Count(text, "@Walk") != 1 {
			t.Errorf("%s must mention Walk exactly once", kind)
		}
		if kind == "relay_clarify" && (!strings.Contains(text, "点名") || !strings.Contains(text, "chainKey")) {
			t.Error("clarification must ask Walk to name a chain")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("%s count=%d want=%d", kind, count, want)
	}
}

func budgetPost(t *testing.T, module *Module, groupID, author, key, text, output string) string {
	t.Helper()
	call := pucktools.Call{AssistantID: author, Tool: "post_group", Arguments: mustJSON(map[string]any{
		"groupId": groupID, "chainKey": key, "text": text, "output": output,
	})}
	result := module.tools.Execute(context.Background(), call)
	if !result.Success {
		t.Fatalf("post_group rejected: %s", result.Code)
	}
	retry := module.tools.Execute(context.Background(), call)
	if !retry.Success || !reflect.DeepEqual(mustJSON(result.Data), mustJSON(retry.Data)) {
		t.Fatal("retry changed the persisted receipt")
	}
	messageID, okay := result.Data["messageId"].(string)
	if !okay || messageID == "" {
		t.Fatal("post_group did not return a message identity")
	}
	return messageID
}

func budgetFinish(t *testing.T, module *Module, author string) {
	t.Helper()
	pending := module.pendingTurn(author)
	if pending.turnID == "" {
		t.Fatal("expected an in-flight turn")
	}
	module.finishBrainTurnMessage(context.Background(), author, pending.turnID, "PUCK_SILENT", "text")
}

func Test0152ChainBudgetSuppressesFurtherPosts(t *testing.T) {
	for _, fixture := range []struct {
		name    string
		outputs []string
	}{
		{"none", []string{"none", "none"}},
		{"commit", []string{"commit", "commit", "commit", "commit", "commit", "commit"}},
		{"pr_state", []string{"pr_state", "pr_state", "pr_state", "pr_state", "pr_state", "pr_state"}},
		{"verdict", []string{"verdict", "verdict", "verdict", "verdict", "verdict", "verdict"}},
		{"alternating", []string{"commit", "pr_state", "verdict", "commit", "pr_state", "verdict"}},
		{"both_limits_at_six", []string{"commit", "pr_state", "verdict", "commit", "none", "none"}},
		{"productive_resets_idle", []string{"none", "commit", "none", "pr_state", "none", "verdict"}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			key := "group:budget-seed"
			sendGroupFixture(t, module, group.ID, "budget-seed", "@Lauren")
			source, idle := "budget-seed", 0
			for index, output := range fixture.outputs {
				author, target := "bot-lauren", "@QA"
				if index%2 == 1 {
					author, target = "bot-qa", "@Lauren"
				}
				pending := module.pendingTurn(author)
				if pending.messageID != source || pending.chainKey != key || len(groupStarts(bridge)) != index+1 {
					t.Fatalf("hop %d did not continue the previous post exactly once", index+1)
				}
				source = budgetPost(t, module, group.ID, author, key, target, output)
				budgetFinish(t, module, author)
				if output == "none" {
					idle++
				} else {
					idle = 0
				}
				wantStatus, wantStarts, wantNotices := "active", index+2, 0
				if index == len(fixture.outputs)-1 {
					wantStatus, wantStarts, wantNotices = "stopped", index+1, 1
				}
				chain := budgetChain(t, module, group.ID, key)
				if chain.Status != wantStatus || chain.Hops != index+1 || chain.Idle != idle ||
					chain.LastOutput != output || chain.LastMessageID != source || chain.LastAssistantID != author {
					t.Fatalf("hop %d persisted the wrong chain state", index+1)
				}
				if len(groupStarts(bridge)) != wantStarts {
					t.Fatalf("hop %d started an unexpected member", index+1)
				}
				budgetNotice(t, module, group.ID, "relay_stopped", wantNotices)
			}
			before := budgetChain(t, module, group.ID, key)
			assistant, err := module.store.Assistant(context.Background(), "bot-lauren")
			if err != nil {
				t.Fatal(err)
			}
			module.setPending(assistant, "late-group-turn", source, "late-response", module.now(), false, group.ID)
			late := budgetPost(t, module, group.ID, assistant.ID, key, "@QA @QA reviewer", "commit")
			if budgetScalar(t, module, `SELECT json_array_length(result_json,'$.mentions') FROM group_posts WHERE wake_id='late-group-turn'`) != 0 {
				t.Fatal("stopped post receipt retained wake targets")
			}
			budgetFinish(t, module, assistant.ID)
			module.pumpAll(context.Background())
			if budgetChain(t, module, group.ID, key) != before || len(groupStarts(bridge)) != len(fixture.outputs) {
				t.Fatal("another post_group resumed a stopped chain or woke a member")
			}
			if budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE id=?`, late) != 1 ||
				budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 ||
				budgetScalar(t, module, `SELECT count(*) FROM bot_inbox WHERE source='group'`) != 0 {
				t.Fatal("stopped post was lost or enqueued another delivery")
			}
			budgetNotice(t, module, group.ID, "relay_stopped", 1)
		})
	}
}

func Test0152UnmentionedPostConsumesChainBudget(t *testing.T) {
	module, bridge, group := groupFixture(t)
	sendGroupFixture(t, module, group.ID, "unmentioned-seed", "@Lauren")
	key := "group:unmentioned-seed"
	message := budgetPost(t, module, group.ID, "bot-lauren", key, "本轮没有接棒人", "none")
	budgetFinish(t, module, "bot-lauren")
	chain := budgetChain(t, module, group.ID, key)
	if chain.Hops != 1 || chain.Idle != 1 || chain.LastMessageID != message || len(groupStarts(bridge)) != 1 {
		t.Fatal("unmentioned post did not consume exactly one hop")
	}
}

func seedBudgetStoppedChain(t *testing.T, module *Module, groupID, key string) {
	t.Helper()
	now := nowText(module.now())
	_, err := module.store.db.Exec(`INSERT INTO group_relay_chains(id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,last_message_id,last_assistant_id,last_output,created_at,updated_at)
		VALUES(?,?,?,6,2,6,'stopped','previous-post','bot-qa','none',?,?)`, newUUID(), groupID, key, now, now)
	if err != nil {
		t.Fatal(err)
	}
}

func Test0152OwnerResumeContinuesCurrentHop(t *testing.T) {
	for _, fixture := range []struct {
		name, reply, target string
		multiple            bool
	}{
		{"named_with_mention", "org/repo#17 @Lauren", "bot-lauren", true},
		{"named_without_mention", "继续 org/repo#17", "bot-qa", true},
		{"issue_without_mention", "继续 #17", "bot-qa", true},
		{"single_unmentioned", "继续", "bot-qa", false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			key := "org/repo#17"
			seedBudgetStoppedChain(t, module, group.ID, key)
			before := budgetChain(t, module, group.ID, key)
			var other relayChain
			if fixture.multiple {
				seedBudgetStoppedChain(t, module, group.ID, "org/repo#18")
				other = budgetChain(t, module, group.ID, "org/repo#18")
			}
			sendGroupFixture(t, module, group.ID, "owner-current", fixture.reply)
			sendGroupFixture(t, module, group.ID, "owner-current", fixture.reply)
			want := before
			want.Status, want.Hops, want.Idle = "active", 0, 0
			if budgetChain(t, module, group.ID, key) != want {
				t.Fatal("owner reply did not reset only the chosen chain's counters")
			}
			pending := module.pendingTurn(fixture.target)
			if pending.groupID != group.ID || pending.chainKey != key || pending.messageID != "owner-current" ||
				pending.wake.TaskKey != "group:owner-current" || len(groupStarts(bridge)) != 1 {
				t.Fatal("owner reply replayed history or selected the wrong recipient/source")
			}
			if budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 ||
				budgetScalar(t, module, `SELECT count(*) FROM bot_inbox WHERE source='group'`) != 1 ||
				budgetScalar(t, module, `SELECT count(*) FROM bot_inbox WHERE assistant_id=? AND source='group' AND message_id='owner-current'`, fixture.target) != 1 {
				t.Fatal("owner reply queued more than its current hop")
			}
			message := budgetPost(t, module, group.ID, fixture.target, "", "接着当前一步", "none")
			budgetFinish(t, module, fixture.target)
			continued := budgetChain(t, module, group.ID, key)
			if continued.Status != "active" || continued.Hops != 1 || continued.Idle != 1 ||
				continued.LastMessageID != message || continued.LastAssistantID != fixture.target || continued.ID != before.ID {
				t.Fatal("continued post did not count as the first hop of the same chain")
			}
			if fixture.multiple && budgetChain(t, module, group.ID, other.Key) != other {
				t.Fatal("owner reply changed an unrelated stopped chain")
			}
			if len(groupStarts(bridge)) != 1 || budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 {
				t.Fatal("resume replayed an older hop")
			}
		})
	}
}

func Test0152AmbiguousOwnerReplyPromptsOnceWithoutResuming(t *testing.T) {
	module, bridge, group := groupFixture(t)
	keys := []string{"org/repo#17", "org/repo#18"}
	var before []relayChain
	for _, key := range keys {
		seedBudgetStoppedChain(t, module, group.ID, key)
		before = append(before, budgetChain(t, module, group.ID, key))
	}
	sendGroupFixture(t, module, group.ID, "ambiguous-current", "继续")
	sendGroupFixture(t, module, group.ID, "ambiguous-current", "继续")
	module.pumpAll(context.Background())
	for index, key := range keys {
		if budgetChain(t, module, group.ID, key) != before[index] {
			t.Fatal("ambiguous owner reply changed a stopped chain")
		}
	}
	if len(groupStarts(bridge)) != 0 || budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 ||
		budgetScalar(t, module, `SELECT count(*) FROM bot_inbox WHERE source='group'`) != 0 {
		t.Fatal("ambiguous owner reply woke a member")
	}
	budgetNotice(t, module, group.ID, "relay_clarify", 1)
}

func Test0152RelaySwitchesAllowInflightCompletionWithoutEnqueue(t *testing.T) {
	for _, scope := range []string{"global", "group", "both"} {
		t.Run(scope, func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			ctx := context.Background()
			sendGroupFixture(t, module, group.ID, "switch-seed", "@Lauren")
			pending := module.pendingTurn("bot-lauren")
			for _, toggle := range []struct {
				scope, method string
				params        map[string]any
			}{
				{"global", "puck.group.relay.setEnabled", map[string]any{"enabled": false}},
				{"group", "puck.group.update", map[string]any{"groupId": group.ID, "relayEnabled": false}},
			} {
				if scope != "both" && scope != toggle.scope {
					continue
				}
				if result := module.Handle(ctx, toggle.method, mustJSON(toggle.params)); result.Error != nil {
					t.Fatalf("switch rejected: %s", result.Error.Code)
				}
			}
			if module.pendingTurn("bot-lauren").turnID != pending.turnID {
				t.Fatal("switch interrupted an in-flight turn")
			}
			sendGroupFixture(t, module, group.ID, "disabled-mention", "@QA @QA reviewer")
			posted := budgetPost(t, module, group.ID, "bot-lauren", "", "@QA @QA reviewer", "commit")
			budgetFinish(t, module, "bot-lauren")
			module.pumpAll(ctx)
			if len(groupStarts(bridge)) != 1 || module.pendingTurn("bot-lauren").turnID != "" ||
				budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 ||
				budgetScalar(t, module, `SELECT count(*) FROM bot_inbox WHERE source='group'`) != 0 {
				t.Fatal("disabled relay enqueued or delivered a mention")
			}
			if budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE id IN (?,?)`, "disabled-mention", posted) != 2 ||
				budgetScalar(t, module, `SELECT count(*) FROM group_posts`) != 1 {
				t.Fatal("disabled relay prevented the running turn from finishing its post")
			}
			bridge.mu.Lock()
			defer bridge.mu.Unlock()
			for _, method := range bridge.calls {
				if method == "puck.brain.turn.interrupt" {
					t.Fatal("switch sent an interrupt")
				}
			}
		})
	}
}

func Test0152ResumeNeverReplaysStoppedQueuedMentions(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	other, err := module.store.Assistant(ctx, "bot-long")
	if err != nil {
		t.Fatal(err)
	}
	module.setPending(other, "occupied-turn", "direct-source", "direct-result", module.now(), false, "")
	sendGroupFixture(t, module, group.ID, "fanout-seed", "@Lauren @QA reviewer")
	key := "group:fanout-seed"
	for index, author := range []string{"bot-lauren", "bot-qa"} {
		target := "@QA"
		if index == 1 {
			target = "@Lauren @QA reviewer"
		}
		budgetPost(t, module, group.ID, author, key, target, "none")
		budgetFinish(t, module, author)
	}
	if budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 {
		t.Fatal("stopping left an old fanout wake queued")
	}
	sendGroupFixture(t, module, group.ID, "current-resume", fmt.Sprintf("%s @Lauren", key))
	budgetFinish(t, module, "bot-long")
	if len(groupStarts(bridge)) != 3 || module.pendingTurn("bot-lauren").messageID != "current-resume" ||
		module.pendingTurn("bot-long").turnID != "" || budgetScalar(t, module, `SELECT count(*) FROM brain_wakes`) != 0 {
		t.Fatal("resume replayed the old fanout instead of continuing the current message")
	}
}
