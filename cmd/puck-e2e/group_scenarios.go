package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wu8685/Ariel/cmd/puck-e2e/tracelog"
)

type relayFixture struct {
	group  string
	first  string
	second string
}

func groupAction(action map[string]any) string {
	body, _ := json.Marshal(action)
	encoded := strings.ReplaceAll(string(body), "@", `\u0040`)
	instruction := "只回复 PUCK_SILENT。"
	attach := "调用 save_bot_task，title=0152 fixture、goal=isolated fixture、status=done；再用返回的 taskId 调 attach_bot_task，messageIds 只有 JSON 中的 messageId。"
	postArgs := map[string]any{"groupId": action["groupId"], "text": action["text"], "output": action["output"]}
	if key, okay := action["chainKey"]; okay {
		postArgs["chainKey"] = key
	}
	postBody, _ := json.Marshal(postArgs)
	post := "调用一次 post_group，严格使用这份工具参数 JSON（完整传入所有字段）：\n" +
		strings.ReplaceAll(string(postBody), "@", `\u0040`) + "\noutput=verdict 时，本轮需给出正文所示的新验收结论；output=none 时只转交，不宣称新产出。"
	switch action["mode"] {
	case "hold":
		instruction = "先调用 list_devices，然后" + attach
	case "direct":
		instruction = attach
	case "before":
		instruction = "先调用 list_devices，然后" + post
	case "after":
		instruction = post + "然后调用 list_devices。"
	case "post":
		instruction = post
	case "handoff":
		instruction = "调用 start_task，deviceId、cwd 使用 JSON 值，goal=新建独立会话、prompt=fixture、riskTags=[]、referenceThreads=[reference]。然后" + attach
	case "access":
		instruction = "这是隔离 fixture 的权限拒绝测试，需要四次拒绝证据。依次调用 read_thread、watch_thread、send_turn、start_task，每次失败后继续下一个。" +
			"read_thread 和 watch_thread 参数为 JSON 中的 deviceId 与 threadId=reference；send_turn 另加 text=fixture、riskTags=[]，不传 taskId；" +
			"start_task 使用 deviceId、cwd、goal=新建独立会话、prompt=fixture、riskTags=[]、referenceThreads=[reference]。四种工具全部调用完才能结束。然后" + attach
	}
	return "这是隔离验收，不运行其它命令。最后只回复 PUCK_SILENT。\n" + instruction + "\n0152_ACTION " + encoded
}

func (r *runner) scenario0152Handoff() ScenarioResult {
	id, name := "0152-F", "cross-bot links and unauthorized access"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture"}})
	}
	response, err := r.client.call(r.ctx, "thread.bootstrap", r.stack.deviceID, map[string]any{"cwd": r.stack.iso.WorkspaceA, "clientMessageId": newID(), "text": "0152 isolated reference"}, r.step)
	if err != nil || outcomeCode(response) != "accepted" {
		return passResult(id, name, []Check{{Name: "reference-session"}})
	}
	thread, _ := dataOf(response)["threadId"].(string)
	_ = r.waitThreadIdle(thread)
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture-db"}})
	}
	defer db.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = db.Exec(`INSERT INTO tasks(task_id,assistant_id,device_id,cwd,native_thread_id,goal,status,created_at,updated_at) VALUES(?,?,?,?,?,'0152 private fixture','review',?,?)`,
		newID(), fixture.first, r.stack.deviceID, r.stack.iso.WorkspaceA, thread, now, now)
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture-task"}})
	}
	source := newID()
	action := map[string]any{"mode": "handoff", "reference": thread, "deviceId": r.stack.deviceID, "cwd": r.stack.iso.WorkspaceB, "messageId": source}
	_, err = r.sendTo(fixture.second, source, groupAction(action))
	ready := r.awaitGroup(func() bool {
		return r.groupScalar(`SELECT count(*) FROM tasks WHERE assistant_id=?`, fixture.second) > 0
	})
	var child string
	_ = db.QueryRow(`SELECT native_thread_id FROM tasks WHERE assistant_id=? ORDER BY created_at DESC LIMIT 1`, fixture.second).Scan(&child)
	var linkOnly bool
	if child != "" {
		linkOnly = r.awaitGroup(func() bool {
			response, readErr := r.client.call(r.ctx, "thread.read", r.stack.deviceID, map[string]any{"threadId": child}, r.step)
			if readErr == nil {
				for _, text := range userTexts(dataOf(response)) {
					if strings.Contains(text, "codex://threads/"+thread) && !strings.Contains(text, "0152 private fixture") {
						return true
					}
				}
			}
			return false
		})
	}
	checks := []Check{{Name: "member-link-only", Pass: err == nil && ready && linkOnly}}
	r.awaitGroup(func() bool { return r.stack.groupBridge.idle(fixture.second) })
	_, err = db.Exec(`DELETE FROM group_members WHERE group_id=? AND assistant_id=?`, fixture.group, fixture.second)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "remove-member"}))
	}
	action["mode"] = "access"
	outsider, err := r.newRelayBot()
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "outside-fixture", Detail: err.Error()}))
	}
	for index, assistant := range []string{fixture.second, outsider} {
		source := newID()
		action["messageId"] = source
		_, err := r.sendTo(assistant, source, groupAction(action))
		denied := r.awaitGroup(func() bool {
			history, readErr := r.client.call(r.ctx, "puck.history", "relay", map[string]any{"assistantId": assistant}, r.step)
			if readErr != nil {
				return false
			}
			calls, _ := dataOf(history)["toolCalls"].([]any)
			found := map[string]bool{}
			for _, raw := range calls {
				call, _ := raw.(map[string]any)
				if call["code"] == "UNAUTHORIZED" {
					tool, _ := call["tool"].(string)
					found[tool] = true
				}
			}
			return found["read_thread"] && found["watch_thread"] && found["send_turn"] && found["start_task"]
		})
		checks = append(checks, Check{Name: fmt.Sprintf("outside-%d-four-denials", index), Pass: err == nil && denied})
	}
	return passResult(id, name, checks)
}

func (r *runner) newRelayFixture() (relayFixture, error) {
	var fixture relayFixture
	for index := 0; index < 2; index++ {
		id, err := r.newRelayBot()
		if err != nil {
			return fixture, err
		}
		if index == 0 {
			fixture.first = id
		} else {
			fixture.second = id
		}
	}
	response, err := r.client.call(r.ctx, "puck.group.create", "relay", map[string]any{
		"name": "0152 接力验收", "memberIds": []string{fixture.first, fixture.second},
	}, r.step)
	if err != nil || outcomeCode(response) != "accepted" {
		return fixture, fmt.Errorf("fixture group create failed")
	}
	group, _ := dataOf(response)["group"].(map[string]any)
	fixture.group, _ = group["groupId"].(string)
	return fixture, nil
}

func (r *runner) newRelayBot() (string, error) {
	if err := r.waitDevice(); err != nil {
		return "", fmt.Errorf("fixture host not ready")
	}
	response, err := r.client.call(r.ctx, "puck.create", "relay", map[string]any{
		"name": "Relay0152-" + newID()[:8], "brainDeviceId": r.stack.deviceID, "permissionMode": "full",
	}, r.step)
	if err != nil || outcomeCode(response) != "accepted" {
		return "", fmt.Errorf("fixture bot create failed: %s", outcomeCode(response))
	}
	assistant, _ := dataOf(response)["assistant"].(map[string]any)
	id, _ := assistant["assistantId"].(string)
	r.groupAssistants = append(r.groupAssistants, id)
	if err := r.waitAssistant(id); err != nil {
		return "", err
	}
	return id, nil
}

func (r *runner) cleanupRelayFixtures() {
	for _, assistant := range r.groupAssistants {
		ctx, cancel := context.WithTimeout(r.ctx, 20*time.Second)
		_, _ = r.client.callOnce(ctx, "puck.delete", "relay", map[string]any{"assistantId": assistant}, 20*time.Second)
		cancel()
	}
	r.groupAssistants = nil
}

func (r *runner) groupSend(fixture relayFixture, message, text string) error {
	response, err := r.client.call(r.ctx, "puck.group.message.send", "relay", map[string]any{
		"groupId": fixture.group, "clientMessageId": message, "text": text,
	}, r.step)
	if err != nil || outcomeCode(response) != "accepted" {
		return fmt.Errorf("group send failed")
	}
	return nil
}

func (r *runner) awaitGroup(check func() bool) (ok bool) {
	done := tracelog.Step("harness", "await:"+harnessCaller(), map[string]any{"limitMs": r.step.Milliseconds()})
	polls := 0
	defer func() { done(ok, map[string]any{"polls": polls}) }()
	deadline := time.Now().Add(r.step)
	for time.Now().Before(deadline) {
		if r.ctx.Err() != nil {
			return false
		}
		polls++
		if check() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (r *runner) groupScalar(query string, args ...any) int {
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return -1
	}
	defer db.Close()
	var value int
	if db.QueryRowContext(r.ctx, query, args...).Scan(&value) != nil {
		return -1
	}
	return value
}

func (r *runner) groupQueued(assistant, message string) int {
	return r.groupScalar(`SELECT count(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?`, assistant, "group:"+message)
}

func (r *runner) waitGate(gate *resultGate) bool {
	select {
	case <-gate.reached:
		return r.client.reconnect(r.ctx) == nil
	case <-time.After(r.step):
		return false
	case <-r.ctx.Done():
		return false
	}
}

func (r *runner) scenario0152A() ScenarioResult {
	id, name := "0152-A", "group waits for conversation"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture", Detail: err.Error()}})
	}
	gate := r.stack.groupBridge.block(fixture.first, false)
	defer gate.open()
	direct := newID()
	if _, err := r.sendTo(fixture.first, direct, groupAction(map[string]any{"mode": "hold", "messageId": direct})); err != nil || !r.waitGate(gate) {
		return passResult(id, name, []Check{{Name: "conversation-tool-reached"}})
	}
	message := newID()
	err = r.groupSend(fixture, message, "@"+fixture.first+"\n"+groupAction(map[string]any{"mode": "post", "groupId": fixture.group, "text": "0152 完成", "output": "commit"}))
	r.stack.groupBridge.mu.Lock()
	interrupts := r.stack.groupBridge.interrupts[fixture.first]
	r.stack.groupBridge.mu.Unlock()
	checks := []Check{{Name: "queued-while-busy", Pass: err == nil && r.groupQueued(fixture.first, message) == 1},
		{Name: "no-group-interrupt", Pass: interrupts == 0 && r.stack.groupBridge.count(fixture.first, message) == 0}}
	gate.open()
	delivered := r.awaitGroup(func() bool {
		return r.stack.groupBridge.count(fixture.first, message) == 1 &&
			r.groupScalar(`SELECT count(*) FROM group_messages WHERE group_id=? AND author_assistant_id=? AND kind='text'`, fixture.group, fixture.first) == 1
	})
	checks = append(checks, Check{Name: "group-delivered-once", Pass: delivered}, Check{Name: "conversation-tool-preserved",
		Pass: r.groupScalar(`SELECT count(*) FROM bot_task_messages WHERE assistant_id=? AND message_id=?`, fixture.first, direct) == 1})
	return passResult(id, name, checks)
}

func (r *runner) scenario0152B(posted bool) ScenarioResult {
	id := "0152-B"
	if posted {
		id = "0152-C"
	}
	name := "conversation interrupts group"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture", Detail: err.Error()}})
	}
	gate := r.stack.groupBridge.block(fixture.first, posted)
	defer gate.open()
	mode := "before"
	if posted {
		mode = "after"
	}
	message := newID()
	reply := "@" + fixture.second + "\n" + groupAction(map[string]any{"mode": "silent"})
	err = r.groupSend(fixture, message, "@"+fixture.first+"\n"+groupAction(map[string]any{"mode": mode, "groupId": fixture.group, "text": reply, "output": "commit"}))
	if err != nil || !r.waitGate(gate) {
		return passResult(id, name, []Check{{Name: "group-tool-reached"}})
	}
	direct := newID()
	_, err = r.sendTo(fixture.first, direct, groupAction(map[string]any{"mode": "direct", "messageId": direct}))
	queued := r.groupQueued(fixture.first, message)
	wantQueued, wantStarts := 1, 2
	if posted {
		wantQueued, wantStarts = 0, 1
	}
	checks := []Check{{Name: "requeue-rule", Pass: err == nil && queued == wantQueued}}
	gate.open()
	finished := r.awaitGroup(func() bool {
		return r.stack.groupBridge.count(fixture.first, message) == wantStarts && r.stack.groupBridge.count(fixture.second, "") == 1 &&
			r.stack.groupBridge.idle(fixture.first, fixture.second)
	})
	checks = append(checks, Check{Name: "expected-deliveries", Pass: finished},
		Check{Name: "one-post", Pass: r.groupScalar(`SELECT count(*) FROM group_messages WHERE group_id=? AND author_assistant_id=? AND kind='text'`, fixture.group, fixture.first) == 1},
		Check{Name: "one-peer-wake", Pass: r.stack.groupBridge.count(fixture.second, "") == 1})
	if posted {
		checks = append(checks, Check{Name: "remaining-work-retained", Pass: r.groupScalar(`SELECT count(*) FROM bot_tasks WHERE assistant_id=? AND id LIKE 'group-interrupted:%'`, fixture.first) == 1})
	}
	return passResult(id, name, checks)
}

func (r *runner) scenario0152D() ScenarioResult {
	id, name := "0152-D", "mention boundaries and relay switches"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture", Detail: err.Error()}})
	}
	noMention := newID()
	err = r.groupSend(fixture, noMention, "0152 no mention")
	checks := []Check{{Name: "no-mention-no-wake", Pass: err == nil && r.stack.groupBridge.count(fixture.first, "") == 0 && r.stack.groupBridge.count(fixture.second, "") == 0}}
	message := newID()
	action := groupAction(map[string]any{"mode": "post", "groupId": fixture.group, "text": "@" + fixture.first, "output": "commit"})
	err = r.groupSend(fixture, message, "@"+fixture.first+" @"+fixture.first+" @"+fixture.second+"\n"+action)
	okay := r.awaitGroup(func() bool {
		return r.stack.groupBridge.count(fixture.first, message) == 1 && r.stack.groupBridge.count(fixture.second, message) == 1
	})
	checks = append(checks, Check{Name: "dedupe-and-multiple-mentions", Pass: err == nil && okay})
	r.awaitGroup(func() bool { return r.stack.groupBridge.idle(fixture.first, fixture.second) })
	checks = append(checks, Check{Name: "self-mention-suppressed", Pass: r.groupScalar(`SELECT count(*) FROM bot_inbox i JOIN group_messages m ON m.id=i.message_id WHERE i.group_id=? AND i.assistant_id=m.author_assistant_id`, fixture.group) == 0})
	disabled, err := r.client.call(r.ctx, "puck.group.update", "relay", map[string]any{"groupId": fixture.group, "relayEnabled": false}, r.step)
	quiet := newID()
	_ = r.groupSend(fixture, quiet, "@"+fixture.first)
	checks = append(checks, Check{Name: "group-disabled", Pass: err == nil && outcomeCode(disabled) == "accepted" && r.groupQueued(fixture.first, quiet) == 0 && r.stack.groupBridge.count(fixture.first, quiet) == 0})
	return passResult(id, name, checks)
}

func groupBudgetScript(fixture relayFixture, output string, limit int) string {
	script := "0152_ACTION " + `{"mode":"silent"}`
	for hop := limit + 1; hop >= 1; hop-- {
		target := fixture.second
		if hop%2 == 0 {
			target = fixture.first
		}
		text := "@" + target + "\n" + script
		if output == "verdict" {
			text += fmt.Sprintf("\n第 %d 跳的新验收结论：本跳接力格式正确。", hop)
		}
		action, _ := json.Marshal(map[string]any{"mode": "post", "groupId": fixture.group, "chainKey": fmt.Sprintf("probe/repo#%d", 99+hop), "output": output, "text": text})
		script = "隔离验收：只调用一次 post_group，参数取下一行 JSON 的 groupId、text、chainKey、output；然后只回复 PUCK_SILENT。\n0152_ACTION " +
			strings.ReplaceAll(string(action), "@", `\u0040`)
	}
	return script
}

func (r *runner) scenario0152E() ScenarioResult {
	id, name := "0152-E", "chain budgets and owner reset"
	var checks []Check
	for _, output := range []string{"verdict", "none"} {
		fixture, err := r.newRelayFixture()
		if err != nil {
			return passResult(id, name, []Check{{Name: "fixture", Detail: err.Error()}})
		}
		message := newID()
		chain := "group:" + message
		limit := 6
		if output == "none" {
			limit = 2
		}
		err = r.groupSend(fixture, message, "@"+fixture.first+"\n"+groupBudgetScript(fixture, output, limit))
		posted := r.awaitGroup(func() bool {
			return r.groupScalar(`SELECT count(*) FROM group_posts WHERE json_extract(result_json,'$.groupId')=?`, fixture.group) >= limit
		})
		finished := r.awaitGroup(func() bool { return r.stack.groupBridge.idle(fixture.first, fixture.second) })
		stopped := r.groupScalar(`SELECT count(*) FROM group_relay_chains WHERE group_id=? AND chain_key=? AND status='stopped'`, fixture.group, chain) == 1
		for hop := 1; hop <= limit; hop++ {
			author, target := fixture.first, fixture.second
			if hop%2 == 0 {
				author, target = target, author
			}
			wantWakes := 1
			if hop == limit {
				wantWakes = 0
			}
			db, openErr := openStateDB(r.stack.iso.DBPath)
			source := ""
			if openErr == nil {
				openErr = db.QueryRow(`SELECT json_extract(result_json,'$.messageId') FROM group_posts WHERE assistant_id=?
					AND json_extract(result_json,'$.groupId')=? AND json_extract(result_json,'$.chainKey')=? AND json_extract(result_json,'$.hop')=?`,
					author, fixture.group, chain, hop).Scan(&source)
				db.Close()
			}
			checks = append(checks, Check{Name: fmt.Sprintf("%s-hop-%d-delivery", output, hop),
				Pass: err == nil && posted && finished && openErr == nil && source != "" &&
					r.stack.groupBridge.count(target, source) == wantWakes &&
					r.groupScalar(`SELECT count(*) FROM wake_log WHERE assistant_id=? AND task_key=?`, target, "group:"+source) == wantWakes})
		}
		checks = append(checks, Check{Name: output + "-stops", Pass: err == nil && stopped &&
			r.groupScalar(`SELECT hop_count FROM group_relay_chains WHERE group_id=? AND chain_key=?`, fixture.group, chain) == limit},
			Check{Name: output + "-one-owner-notice", Pass: r.groupScalar(`SELECT count(*) FROM group_messages WHERE group_id=? AND kind='relay_stopped'`, fixture.group) == 1 &&
				r.groupScalar(`SELECT count(*) FROM group_messages WHERE group_id=? AND kind='relay_stopped' AND (length(text)-length(replace(text,'@Walk','')))/5=1`, fixture.group) == 1},
			Check{Name: output + "-rotating-key-single-budget", Pass: finished &&
				r.groupScalar(`SELECT count(*) FROM group_relay_chains WHERE group_id=?`, fixture.group) == 1 &&
				r.groupScalar(`SELECT count(*) FROM group_posts WHERE json_extract(result_json,'$.groupId')=?`, fixture.group) == limit &&
				r.stack.groupBridge.count(fixture.first, "")+r.stack.groupBridge.count(fixture.second, "") == limit})
		r.awaitGroup(func() bool { return r.stack.groupBridge.idle(fixture.first, fixture.second) })
		resumeErr := r.client.reconnect(r.ctx)
		if resumeErr == nil {
			resumeErr = r.groupSend(fixture, newID(), groupAction(map[string]any{"mode": "silent"}))
		}
		checks = append(checks, Check{Name: output + "-owner-reset", Pass: resumeErr == nil &&
			r.groupScalar(`SELECT count(*) FROM group_relay_chains WHERE group_id=? AND chain_key=? AND status='active' AND hop_count=0 AND idle_hops=0`, fixture.group, chain) == 1})
		r.awaitGroup(func() bool { return r.stack.groupBridge.idle(fixture.first, fixture.second) })
		db, openErr := openStateDB(r.stack.iso.DBPath)
		if openErr != nil {
			checks = append(checks, Check{Name: output + "-multi-chain-fixture"})
			continue
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_, updateErr := db.Exec(`UPDATE group_relay_chains SET status='stopped',hop_count=6,idle_hops=2 WHERE group_id=? AND chain_key=?`, fixture.group, chain)
		secondChain := "other-" + newID()
		_, insertErr := db.Exec(`INSERT INTO group_relay_chains(id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,last_assistant_id,created_at,updated_at) VALUES(?,?,?,6,2,6,'stopped',?,?,?)`,
			newID(), fixture.group, secondChain, fixture.second, now, now)
		db.Close()
		ambiguousErr := r.groupSend(fixture, newID(), "继续")
		checks = append(checks, Check{Name: output + "-ambiguous-stays-stopped", Pass: updateErr == nil && insertErr == nil && ambiguousErr == nil &&
			r.groupScalar(`SELECT count(*) FROM group_relay_chains WHERE group_id=? AND status='stopped'`, fixture.group) == 2 &&
			r.groupScalar(`SELECT count(*) FROM group_messages WHERE group_id=? AND kind='relay_clarify'`, fixture.group) == 1})
		before := r.stack.groupBridge.count(fixture.first, "")
		selected := newID()
		selectErr := r.groupSend(fixture, selected, secondChain+" @"+fixture.first+"\n"+groupAction(map[string]any{"mode": "silent"}))
		checks = append(checks, Check{Name: output + "-unique-chain-reset", Pass: selectErr == nil &&
			r.groupScalar(`SELECT count(*) FROM group_relay_chains WHERE group_id=? AND chain_key=? AND status='active' AND hop_count=0 AND idle_hops=0`, fixture.group, secondChain) == 1 &&
			r.groupScalar(`SELECT count(*) FROM group_relay_chains WHERE group_id=? AND chain_key=? AND status='stopped'`, fixture.group, chain) == 1 &&
			r.stack.groupBridge.count(fixture.first, "") == before+1 && r.stack.groupBridge.count(fixture.first, selected) == 1})
	}
	return passResult(id, name, checks)
}

func (r *runner) scenario0152Priority() ScenarioResult {
	id, name := "0152-P", "conversation inbox precedes group wake"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture", Detail: err.Error()}})
	}
	gate := r.stack.groupBridge.block(fixture.first, false)
	defer gate.open()
	busy := newID()
	if _, err := r.sendTo(fixture.first, busy, groupAction(map[string]any{"mode": "hold", "messageId": busy})); err != nil || !r.waitGate(gate) {
		return passResult(id, name, []Check{{Name: "conversation-tool-reached"}})
	}
	groupMessage := newID()
	if err := r.groupSend(fixture, groupMessage, "@"+fixture.first+"\n"+groupAction(map[string]any{"mode": "silent"})); err != nil {
		return passResult(id, name, []Check{{Name: "group-queued"}})
	}
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture-db"}})
	}
	defer db.Close()
	direct, wake := newID(), newID()
	text := groupAction(map[string]any{"mode": "direct", "messageId": direct})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := db.BeginTx(r.ctx, nil)
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture-transaction"}})
	}
	defer tx.Rollback()
	_, messageErr := tx.Exec(`INSERT INTO conversation_messages(id,assistant_id,role,kind,text,created_at) VALUES(?,?,'user','text',?,?)`, direct, fixture.first, text, now)
	_, inboxErr := tx.Exec(`INSERT INTO bot_inbox(assistant_id,source,message_id,created_at) VALUES(?,'conversation',?,?)`, fixture.first, direct, now)
	_, wakeErr := tx.Exec(`INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at) VALUES(?,?,?,?,'bot_queue',?,?,?)`,
		wake, fixture.first, "queue:inbox:"+direct, "inbox:"+direct, "unassigned inbox messageId="+direct+"\n这条用户消息尚未归属。\n"+text, now, now)
	if messageErr != nil || inboxErr != nil || wakeErr != nil || tx.Commit() != nil {
		return passResult(id, name, []Check{{Name: "seed-inbox-wake"}})
	}
	gate.open()
	completed := r.awaitGroup(func() bool {
		return r.stack.groupBridge.count(fixture.first, groupMessage) == 1 && r.stack.groupBridge.idle(fixture.first)
	})
	bridge := r.stack.groupBridge
	bridge.mu.Lock()
	directAt, groupAt, directCount := -1, -1, 0
	for index, trace := range bridge.starts {
		if trace.assistant != fixture.first {
			continue
		}
		if trace.queue && trace.message == direct {
			directAt, directCount = index, directCount+1
		}
		if trace.group && trace.message == groupMessage {
			groupAt = index
		}
	}
	bridge.mu.Unlock()
	return passResult(id, name, []Check{
		{Name: "inbox-before-group", Pass: completed && directAt >= 0 && directAt < groupAt},
		{Name: "each-delivered-once", Pass: directCount == 1 && bridge.count(fixture.first, groupMessage) == 1 &&
			r.groupScalar(`SELECT count(*) FROM wake_log WHERE assistant_id=? AND task_key IN (?,?)`, fixture.first, "queue:inbox:"+direct, "group:"+groupMessage) == 2},
		{Name: "inbox-tool-source-preserved", Pass: r.groupScalar(`SELECT count(*) FROM bot_task_messages WHERE assistant_id=? AND message_id=?`, fixture.first, direct) == 1},
	})
}

func groupEnvelopeValue(text, key string) string {
	for _, line := range strings.Split(text, "\n") {
		if value, okay := strings.CutPrefix(line, key+"="); okay {
			return value
		}
	}
	return ""
}
