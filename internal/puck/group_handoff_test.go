package puck

import (
	"context"
	"strings"
	"testing"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

func Test0152CrossBotHandoffReadOnlyAndMembership(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := context.Background()
	threadID := "11111111-1111-4111-8111-111111111152"
	task := Task{ID: "handoff-task-0152", AssistantID: "bot-lauren", DeviceID: "exec-a",
		CWD: "/fixture/project", NativeThreadID: threadID, Goal: "PRIVATE_GOAL", LastSummary: "PRIVATE_SUMMARY", Status: "review"}
	if err := module.store.UpsertTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	bridge.snapshots = map[string]map[string]any{"exec-a\x00" + threadID: {"thread": map[string]any{
		"id": threadID, "title": "PRIVATE_TITLE", "cwd": "/fixture/project", "turns": []any{},
	}}}
	backend := toolBackend{module: module}
	handoff, err := backend.HandoffContext(ctx, pucktools.HandoffQuery{AssistantID: "bot-qa", ReferenceThreads: []string{threadID}})
	if err != nil {
		t.Fatal(err)
	}
	pack := pucktools.AppendHandoff("执行目标", handoff)
	if !strings.Contains(pack, "codex://threads/"+threadID) || strings.Contains(pack, "PRIVATE_") {
		t.Fatal("same-group handoff must contain links without source prose")
	}
	for _, tool := range []string{"watch_thread", "send_turn", "read_thread"} {
		args := map[string]any{"deviceId": "exec-a", "threadId": threadID}
		if tool == "send_turn" {
			args["text"], args["riskTags"] = "继续", []string{}
		}
		result := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-qa", Tool: tool, Arguments: mustJSON(args)})
		if tool == "read_thread" {
			if !result.Success {
				t.Fatalf("member read failed: %s", result.Code)
			}
		} else if result.Code != "UNAUTHORIZED" {
			t.Fatalf("member %s code=%s", tool, result.Code)
		}
	}
	if _, err := module.store.db.Exec(`DELETE FROM group_members WHERE group_id=? AND assistant_id='bot-qa'`, group.ID); err != nil {
		t.Fatal(err)
	}
	_, err = backend.HandoffContext(ctx, pucktools.HandoffQuery{AssistantID: "bot-qa", ReferenceThreads: []string{threadID}})
	if err == nil || !strings.Contains(err.Error(), "UNAUTHORIZED") {
		t.Fatal("removed member could read reference")
	}
	_, err = backend.HandoffContext(ctx, pucktools.HandoffQuery{AssistantID: "bot-qa", Instruction: "read " + threadID})
	if err == nil || !strings.Contains(err.Error(), "UNAUTHORIZED") {
		t.Fatal("foreign reference in prose must be denied")
	}
	for _, tool := range []string{"read_thread", "watch_thread", "send_turn"} {
		args := map[string]any{"deviceId": "exec-a", "threadId": threadID}
		if tool == "send_turn" {
			args["text"], args["riskTags"] = "继续", []string{}
		}
		result := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-qa", Tool: tool, Arguments: mustJSON(args)})
		if result.Code != "UNAUTHORIZED" {
			t.Fatalf("outside %s code=%s", tool, result.Code)
		}
	}
}
