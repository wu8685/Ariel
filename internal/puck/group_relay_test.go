package puck

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
	"github.com/wu8685/Ariel/internal/relay"
)

func groupFixture(t *testing.T) (*Module, *fakeModuleBridge, Group) {
	t.Helper()
	return groupFixtureWithClock(t, realWakeClock{})
}

func groupFixtureWithClock(t *testing.T, clock WakeClock) (*Module, *fakeModuleBridge, Group) {
	t.Helper()
	bridge := &fakeModuleBridge{}
	module, err := NewModuleWithClock(t.TempDir(), bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { module.Close() })
	ctx := context.Background()
	group := Group{ID: "group-fixture", Name: "接力", Members: []GroupMember{
		{AssistantID: "bot-lauren", Name: "Lauren"},
		{AssistantID: "bot-qa", Name: "QA"},
		{AssistantID: "bot-long", Name: "QA reviewer"},
	}}
	for _, member := range group.Members {
		err := module.store.CreateAssistant(ctx, Assistant{
			ID: member.AssistantID, Name: member.Name, BrainDeviceID: "brain-a",
			BrainCWD: "agent-managed", BrainThreadID: "brain-" + member.AssistantID,
			ToolsetVersion: currentToolsetVersion, Status: "ready", Policy: `{"permissionMode":"full"}`,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := module.store.CreateGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	return module, bridge, group
}

func sendGroupFixture(t *testing.T, module *Module, groupID, messageID, text string) {
	t.Helper()
	result := module.Handle(context.Background(), "puck.group.message.send", mustJSON(map[string]any{
		"groupId": groupID, "clientMessageId": messageID, "text": text,
	}))
	if result.Error != nil {
		t.Fatalf("group send rejected: %s", result.Error.Code)
	}
}

func groupStarts(bridge *fakeModuleBridge) []string {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	var turns []string
	for index, method := range bridge.calls {
		if method == "puck.brain.turn.start" {
			var params struct{ Text string }
			_ = json.Unmarshal(bridge.params[index], &params)
			if strings.Contains(params.Text, "kind=group_mention") {
				turns = append(turns, params.Text)
			}
		}
	}
	return turns
}

func Test0152GroupMentionsQueueWithoutInterruptingConversation(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	assistant, _ := module.store.Assistant(ctx, group.Members[0].AssistantID)
	module.setPending(assistant, "conversation-turn", "direct-message", "direct-response", module.now(), false, "")
	sendGroupFixture(t, module, group.ID, "mention-busy", "@Lauren 请处理 @Lauren")
	if pending := module.pendingTurn(assistant.ID); pending.turnID != "conversation-turn" {
		t.Fatal("group mention interrupted the conversation")
	}
	bridge.mu.Lock()
	for _, method := range bridge.calls {
		if method == "puck.brain.turn.interrupt" {
			t.Error("group mention sent interrupt")
		}
	}
	bridge.mu.Unlock()
	wakes, err := module.store.BrainWakes(ctx, assistant.ID)
	if err != nil || len(wakes) != 1 || wakes[0].TaskKey != "group:mention-busy" || wakes[0].DedupeKey != "group:mention-busy:"+assistant.ID {
		t.Fatalf("queued wakes=%v err=%v", wakes, err)
	}
	module.finishBrainTurnMessage(ctx, assistant.ID, "conversation-turn", "PUCK_SILENT", "text")
	if len(groupStarts(bridge)) != 1 {
		t.Fatal("turn end did not deliver exactly one group wake")
	}
	if module.sourceMessageID(ctx, assistant.ID) != "mention-busy" {
		t.Fatal("group wake lost its source message")
	}
}

func Test0152MentionBoundaries(t *testing.T) {
	for _, fixture := range []struct {
		name, text string
		want       int
	}{
		{"none", "大家好", 0},
		{"duplicate", "@Lauren @Lauren", 1},
		{"longest", "@QA reviewer", 1},
		{"multiple", "@Lauren @QA", 2},
		{"id", "@bot-qa", 1},
		{"exact-id", "@bot-qa-suffix", 0},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			sendGroupFixture(t, module, group.ID, "mention", fixture.text)
			if actual := len(groupStarts(bridge)); actual != fixture.want {
				t.Fatalf("delivered=%d want=%d", actual, fixture.want)
			}
			sendGroupFixture(t, module, group.ID, "mention", fixture.text)
			if actual := len(groupStarts(bridge)); actual != fixture.want {
				t.Fatal("duplicate user message delivered twice")
			}
		})
	}
}

func Test0152GroupPostIdempotentAndInterruptRequeue(t *testing.T) {
	for _, posted := range []bool{false, true} {
		t.Run(fmt.Sprintf("posted=%t", posted), func(t *testing.T) {
			module, bridge, group := groupFixture(t)
			ctx := context.Background()
			id := group.Members[0].AssistantID
			sendGroupFixture(t, module, group.ID, "mention", "@Lauren")
			call := pucktools.Call{AssistantID: id, Tool: "post_group", Arguments: mustJSON(map[string]any{
				"groupId": group.ID, "text": "@QA @QA @Lauren", "output": "commit",
			})}
			var messageID, wakeID any
			if posted {
				result := module.tools.Execute(ctx, call)
				if !result.Success || result.Data["wakeId"] == "" {
					t.Fatalf("post_group rejected: %s", result.Code)
				}
				messageID, wakeID = result.Data["messageId"], result.Data["wakeId"]
				again := module.tools.Execute(ctx, call)
				if !again.Success || again.Data["messageId"] != messageID || again.Data["wakeId"] != wakeID {
					t.Fatal("post_group was not idempotent")
				}
			}
			response := module.Handle(ctx, "puck.message.send", mustJSON(map[string]any{
				"assistantId": id, "clientMessageId": "direct", "text": "请先处理私聊",
			}))
			if response.Error != nil {
				t.Fatalf("conversation rejected: %s", response.Error.Code)
			}
			bridge.mu.Lock()
			for index, method := range bridge.calls {
				if method == "puck.brain.turn.interrupt" {
					var params map[string]any
					_ = json.Unmarshal(bridge.params[index], &params)
					if params["turnId"] == nil || params["expectedTurnId"] != nil {
						t.Error("interrupt does not use the Brain wire contract")
					}
				}
			}
			bridge.mu.Unlock()
			wakes, _ := module.store.BrainWakes(ctx, id)
			count := 0
			for _, wake := range wakes {
				if wake.TaskKey == "group:mention" {
					count++
				}
			}
			if posted && count != 0 || !posted && count != 1 {
				t.Fatalf("requeued=%d posted=%t", count, posted)
			}
			if posted && len(groupStarts(bridge)) != 2 {
				t.Fatal("self mention or duplicate mention woke an extra bot")
			}
		})
	}
}

func Test0152SchemaMigrationAtomicity(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure=%t", fail), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "puck.db")
			store, err := OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			_, err = store.db.Exec(`DROP TABLE bot_inbox;
				CREATE TABLE bot_inbox(assistant_id TEXT NOT NULL,message_id TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(assistant_id,message_id));
				INSERT INTO bot_inbox VALUES('a','m','2026-11-28T01:02:03.123456Z'),('b','m','unchanged');
				DROP TABLE IF EXISTS group_relay_chains;
				PRAGMA user_version=13`)
			if err != nil {
				t.Fatal(err)
			}
			if fail {
				if _, err := store.db.Exec(`CREATE VIEW group_relay_chains AS SELECT 1`); err != nil {
					t.Fatal(err)
				}
			}
			err = store.migrate(context.Background())
			var version int
			_ = store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
			if fail {
				if err == nil || version != 13 {
					t.Fatalf("failure did not roll back: version=%d err=%v", version, err)
				}
				var columns int
				_ = store.db.QueryRow(`SELECT count(*) FROM pragma_table_info('bot_inbox')`).Scan(&columns)
				if columns != 3 {
					t.Fatal("failed migration changed inbox columns")
				}
			} else {
				if err != nil || version != storeSchemaVersion {
					t.Fatalf("migration version=%d err=%v", version, err)
				}
				var migrated int
				err = store.db.QueryRow(`SELECT count(*) FROM bot_inbox WHERE source='conversation' AND group_id=''`).Scan(&migrated)
				if err != nil || migrated != 2 {
					t.Fatalf("migration lost source rows: %d %v", migrated, err)
				}
			}
			var rows string
			err = store.db.QueryRow(`SELECT group_concat(assistant_id||'|'||message_id||'|'||created_at,';') FROM (SELECT * FROM bot_inbox ORDER BY assistant_id)`).Scan(&rows)
			if err != nil || rows != "a|m|2026-11-28T01:02:03.123456Z;b|m|unchanged" {
				t.Fatal("migration changed original inbox contents")
			}
		})
	}
}

func Test0152GroupWindowIndependentOfTaskWindow(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := context.Background()
	id := group.Members[0].AssistantID
	now := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)
	for index := 0; index < 20; index++ {
		if err := module.store.RecordWake(ctx, id, fmt.Sprintf("group:%d", index), now); err != nil {
			t.Fatal(err)
		}
	}
	if got := module.nextWakeTimeLocked(ctx, id, "group:21", now); !got.Equal(now.Add(time.Minute)) {
		t.Fatalf("group window did not defer 21st wake: %v", got)
	}
	if got := module.nextWakeTimeLocked(ctx, id, "task-new", now); !got.Equal(now) {
		t.Fatalf("group wakes consumed task window: %v", got)
	}
}

func Test0152ChainStopsOnceAndOwnerReplyResets(t *testing.T) {
	for _, fixture := range []struct {
		name, output string
		hopCap       int
	}{
		{"none", "none", 6},
		{"commit", "commit", 6},
		{"pr_state", "pr_state", 6},
		{"verdict", "verdict", 6},
		{"both_limits", "none", 2},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			module, _, group := groupFixture(t)
			ctx := context.Background()
			settings := module.Handle(ctx, "puck.group.update", mustJSON(map[string]any{"groupId": group.ID, "hopCap": fixture.hopCap}))
			if settings.Error != nil {
				t.Fatalf("group cap rejected: %s", settings.Error.Code)
			}
			sendGroupFixture(t, module, group.ID, "chain-seed", "@Lauren")
			limit := fixture.hopCap
			if fixture.output == "none" {
				limit = 2
			}
			for hop := 0; hop < limit; hop++ {
				author, target := "bot-lauren", "QA"
				if hop%2 == 1 {
					author, target = "bot-qa", "Lauren"
				}
				pending := module.pendingTurn(author)
				if pending.groupID == "" {
					t.Fatalf("hop %d was not delivered", hop+1)
				}
				call := pucktools.Call{AssistantID: author, Tool: "post_group", Arguments: mustJSON(map[string]any{
					"groupId": group.ID, "text": "@" + target, "output": fixture.output,
				})}
				result := module.tools.Execute(ctx, call)
				if !result.Success {
					t.Fatalf("hop %d failed: %s", hop+1, result.Code)
				}
				retry := module.tools.Execute(ctx, call)
				if !retry.Success || retry.Data["messageId"] != result.Data["messageId"] {
					t.Fatal("retry was not idempotent")
				}
				module.finishBrainTurnMessage(ctx, author, pending.turnID, "PUCK_SILENT", "text")
				if hop+1 < limit {
					next := "bot-qa"
					if author == next {
						next = "bot-lauren"
					}
					module.store.db.Exec(`DELETE FROM wake_log WHERE assistant_id=?`, next)
					module.store.db.Exec(`UPDATE brain_wakes SET not_before=? WHERE assistant_id=?`, nowText(module.now()), next)
					module.pumpAssistant(ctx, next)
				}
			}
			var status string
			var hops, idle, notices int
			err := module.store.db.QueryRow(`SELECT status,hop_count,idle_hops FROM group_relay_chains WHERE group_id=?`, group.ID).Scan(&status, &hops, &idle)
			wantIdle := 0
			if fixture.output == "none" {
				wantIdle = 2
			}
			if err != nil || status != "stopped" || hops != limit || idle != wantIdle {
				t.Fatalf("chain status=%s hops=%d idle=%d err=%v", status, hops, idle, err)
			}
			module.store.db.QueryRow(`SELECT count(*) FROM group_messages WHERE group_id=? AND kind='relay_stopped'`, group.ID).Scan(&notices)
			if notices != 1 {
				t.Fatalf("stop notices=%d", notices)
			}
			sendGroupFixture(t, module, group.ID, "owner-resume", "继续")
			module.store.db.QueryRow(`SELECT status,hop_count,idle_hops FROM group_relay_chains WHERE group_id=?`, group.ID).Scan(&status, &hops, &notices)
			if status != "active" || hops != 0 || notices != 0 {
				t.Fatalf("owner reply did not reset: %s %d %d", status, hops, notices)
			}
		})
	}
}

func Test0152SettingsAndConversationSourceIsolation(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	update := module.Handle(ctx, "puck.group.update", mustJSON(map[string]any{
		"groupId": group.ID, "unmentionedPolicy": "owner", "ownerAssistantId": "bot-qa", "hopCap": 6,
	}))
	if update.Error != nil {
		t.Fatal("group settings unsupported")
	}
	sendGroupFixture(t, module, group.ID, "owner", "未点名")
	if module.pendingTurn("bot-qa").groupID != group.ID || len(groupStarts(bridge)) != 1 {
		t.Fatal("owner policy did not wake just owner")
	}
	if oldest, err := module.store.OldestInbox(ctx, "bot-qa", ""); err != nil || oldest != "" {
		t.Fatal("group inbox was scheduled as conversation")
	}
	if err := module.store.AddInbox(ctx, "bot-qa", "owner", module.now()); err != nil {
		t.Fatal("conversation and group id collision")
	}
	disabled := module.Handle(ctx, "puck.group.relay.setEnabled", json.RawMessage(`{"enabled":false}`))
	if disabled.Error != nil {
		t.Fatal("global switch unsupported")
	}
	sendGroupFixture(t, module, group.ID, "disabled", "@Lauren")
	if len(groupStarts(bridge)) != 1 {
		t.Fatal("disabled relay woke a bot")
	}
}

func Test0152StaleGroupToolCallCannotPostFromNewConversation(t *testing.T) {
	module, bridge, group := groupFixture(t)
	bridge.turnIDs = []string{"group-turn", "direct-turn"}
	sendGroupFixture(t, module, group.ID, "stale-mention", "@Lauren")
	ctx := context.Background()
	result := module.Handle(ctx, "puck.message.send", mustJSON(map[string]any{"assistantId": "bot-lauren", "clientMessageId": "new-direct", "text": "新的私聊"}))
	if result.Error != nil {
		t.Fatal(result.Error.Code)
	}
	module.handleBrainEvent(ctx, relay.BrainEvent{AssistantID: "bot-lauren", DeviceID: "brain-a", ThreadID: "brain-bot-lauren", Name: "puck.brain.toolCall",
		Payload: mustJSON(map[string]any{"turnId": "group-turn", "callId": "late-post", "tool": "post_group", "arguments": map[string]any{"groupId": group.ID, "text": "late"}})})
	var count int
	_ = module.store.db.QueryRow(`SELECT count(*) FROM group_messages WHERE group_id=? AND role='assistant'`, group.ID).Scan(&count)
	if count != 0 {
		t.Fatal("stale tool posted using the newer turn's wake identity")
	}
}
