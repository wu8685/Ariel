package puck

import (
	"fmt"
	"testing"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

// QA probe: a bot that supplies a fresh chainKey on every hop escapes the hop cap.
func Test0152QAProbeChainKeyRotationBypassesHopCap(t *testing.T) {
	module, bridge, group := groupFixture(t)
	sendGroupFixture(t, module, group.ID, "probe-seed", "@Lauren")
	hops := 0
	for index := 0; index < 12; index++ {
		author, target := "bot-lauren", "@QA"
		if index%2 == 1 {
			author, target = "bot-qa", "@Lauren"
		}
		if module.pendingTurn(author).turnID == "" {
			break
		}
		budgetPost(t, module, group.ID, author, fmt.Sprintf("probe/repo#%d", index+100), target, "none")
		budgetFinish(t, module, author)
		hops++
	}
	t.Logf("hops=%d groupStarts=%d stoppedNotices=%d chains=%d", hops, len(groupStarts(bridge)),
		budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE kind='relay_stopped'`),
		budgetScalar(t, module, `SELECT count(*) FROM group_relay_chains`))
	if hops > 6 {
		t.Fatalf("relay ran %d hops without stopping (hop cap 6 and idle stop bypassed by rotating chainKey)", hops)
	}
	if hops != 2 || budgetScalar(t, module, `SELECT count(*) FROM group_relay_chains`) != 1 {
		t.Fatal("rotating keys did not stop on the second idle hop in the original chain")
	}
	budgetNotice(t, module, group.ID, "relay_stopped", 1)
}

// QA probe: a post_group from a 1:1 turn with no chain starts a relay that has no chain at all.
func Test0152QAProbeChainlessRelayFromConversationTurn(t *testing.T) {
	module, bridge, group := groupFixture(t)
	ctx := t.Context()
	lauren, _ := module.store.Assistant(ctx, "bot-lauren")
	module.setPending(lauren, "direct-turn", "direct-msg", "direct-resp", module.now(), false, "")
	budgetPost(t, module, group.ID, "bot-lauren", "", "@QA 请看一下", "none")
	budgetFinish(t, module, "bot-lauren")
	hops := 0
	for index := 0; index < 12; index++ {
		author, target := "bot-qa", "@Lauren"
		if index%2 == 1 {
			author, target = "bot-lauren", "@QA"
		}
		if module.pendingTurn(author).turnID == "" {
			break
		}
		budgetPost(t, module, group.ID, author, "", target, "none")
		budgetFinish(t, module, author)
		hops++
	}
	t.Logf("hops=%d groupStarts=%d stoppedNotices=%d chains=%d", hops, len(groupStarts(bridge)),
		budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE kind='relay_stopped'`),
		budgetScalar(t, module, `SELECT count(*) FROM group_relay_chains`))
	if hops > 6 {
		t.Fatalf("chainless relay ran %d hops with output=none and never stopped", hops)
	}
	if hops != 1 || budgetScalar(t, module, `SELECT count(*) FROM group_relay_chains`) != 1 {
		t.Fatal("conversation post was not the first of two bounded idle hops")
	}
	budgetNotice(t, module, group.ID, "relay_stopped", 1)
}

func Test0152QAProbeHopCapBounds(t *testing.T) {
	module, _, group := groupFixture(t)
	for _, c := range []struct {
		cap int
		ok  bool
	}{{1, false}, {2, true}, {20, true}, {21, false}} {
		r := module.Handle(t.Context(), "puck.group.update", mustJSON(map[string]any{"groupId": group.ID, "hopCap": c.cap}))
		if (r.Error == nil) != c.ok {
			t.Errorf("hopCap=%d accepted=%v", c.cap, r.Error == nil)
		}
	}
	r := module.Handle(t.Context(), "puck.group.update", mustJSON(map[string]any{"groupId": group.ID, "unmentionedPolicy": "owner", "ownerAssistantId": "nobody"}))
	if r.Error == nil {
		t.Error("non-member owner accepted")
	}
}

func Test0152QAProbeSecondGroupPostInSameWake(t *testing.T) {
	module, _, group := groupFixture(t)
	ctx := t.Context()
	other := Group{ID: "group-b", Name: "B", Members: []GroupMember{{AssistantID: "bot-lauren", Name: "Lauren"}, {AssistantID: "bot-qa", Name: "QA"}}}
	if err := module.store.CreateGroup(ctx, other); err != nil {
		t.Fatal(err)
	}
	sendGroupFixture(t, module, group.ID, "seed", "@Lauren")
	a := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", Tool: "post_group", Arguments: mustJSON(map[string]any{"groupId": group.ID, "text": "A"})})
	b := module.tools.Execute(ctx, pucktools.Call{AssistantID: "bot-lauren", Tool: "post_group", Arguments: mustJSON(map[string]any{"groupId": other.ID, "text": "B @QA"})})
	t.Logf("a=%v b.success=%v b.groupId=%v", a.Data["groupId"], b.Success, b.Data["groupId"])
	if b.Success && b.Data["groupId"] != other.ID {
		t.Errorf("post to group-b reported success but returned receipt for %v; nothing posted in group-b", b.Data["groupId"])
	}
	if b.Success || b.Code != "WAKE_GROUP_MISMATCH" || budgetScalar(t, module, `SELECT count(*) FROM group_messages WHERE group_id=?`, other.ID) != 0 {
		t.Fatal("cross-group post must fail without writing a message")
	}
}
