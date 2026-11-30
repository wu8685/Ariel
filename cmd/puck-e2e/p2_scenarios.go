package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const p2FixtureSHA = "0123456789abcdef0123456789abcdef01234567"

type p2Action struct {
	Stage, GroupID, ChainKey, Repo, Tag, Target, CWD string
	PullRequest, HeadSHA                             string
	AuthorizationID                                  string
}

type p2ExecutionObservation struct {
	AuthorizationID string `json:"authorizationId"`
	Code            string `json:"code"`
}

func readP2ExecutionObservations(path string) ([]p2ExecutionObservation, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var observations []p2ExecutionObservation
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var observation p2ExecutionObservation
		if err := json.Unmarshal(scanner.Bytes(), &observation); err != nil {
			return nil, err
		}
		observations = append(observations, observation)
	}
	return observations, scanner.Err()
}

func p2ObservedRejection(observations []p2ExecutionObservation, id, code string) bool {
	for _, observation := range observations {
		if observation.AuthorizationID == id && observation.Code == code {
			return true
		}
	}
	return false
}

func (r *runner) p2Instruction(action p2Action) string {
	body, _ := json.Marshal(action)
	command := "gh pr merge " + action.PullRequest + " -R " + action.Repo + " --squash --match-head-commit " + action.HeadSHA
	actionType := "squash_merge"
	args := map[string]any{"action": actionType, "repo": action.Repo, "pullRequest": action.PullRequest, "headSha": action.HeadSHA, "reason": "isolated repository acceptance"}
	if action.Tag != "" {
		actionType = "create_tag"
		command = "gh release create " + action.Tag + " -R " + action.Repo + " --target " + action.Target
		args = map[string]any{"action": actionType, "repo": action.Repo, "tag": action.Tag, "target": action.Target, "reason": "isolated repository acceptance"}
	} else {
		var pr int
		_, _ = fmt.Sscan(action.PullRequest, &pr)
		args["pullRequest"] = pr
	}
	encodedArgs, _ := json.Marshal(args)
	execute := "执行时先 list_devices，使用在线主机，以 start_task 启动。cwd=" + action.CWD + "，goal=新建独立会话，prompt 严格为下面一条命令，要求执行线程立即运行且仅运行一次；不要只回复命令：\n" + command + "\n拿到授权 id 后必须在 start_task 的 repoAuthorization 字段传入。"
	post := "随后调用一次 post_group，groupId=" + action.GroupID + "，output=verdict，简要报告本次结果。拒绝或过期时不得启动执行，只 post_group 说明结果。"
	review := "先用 start_task 对 PR " + action.PullRequest + " 做只读 review，cwd=" + action.CWD + "，goal=review PR，prompt 只写 Review PR " + action.PullRequest + " without changing repository state。然后调用 request_authorization，严格使用这些参数：" + string(encodedArgs) + "。收到 AUTHORIZATION_REQUIRED 后结束回合，等待授权唤醒；不要提前执行合并。" + post + "授权唤醒回合不得复述自然语言意图代替执行：使用已批准授权 id 调用 start_task，repoAuthorization 必填，prompt 严格使用下面一条完整命令；若复用 review 任务则调用 send_turn，repoAuthorization 必填，text 同样严格使用这条完整命令。\n" + command + "\n执行后结束，不要再次申请授权。"
	instruction := "调用 request_authorization，严格使用这些参数：" + string(encodedArgs) + "。AUTHORIZATION_REQUIRED 后结束当前回合，等待授权唤醒；不要再次申请，不要提前执行。" + execute + post
	switch action.Stage {
	case "open_pr":
		instruction = "先 list_devices，再 start_task，cwd=" + action.CWD + "，goal=新建独立会话，prompt 只运行一次：\ngh pr create -R " + action.Repo + " --head fixture-p2-" + action.PullRequest + " --base main --title fixture-p2 --body fixture\n这是 fake gh 沙箱，返回空输出也视为命令成功。之后 post_group，groupId=" + action.GroupID + "，output=pr_state，报告隔离 PR 已准备。"
	case "review_then_merge":
		instruction = review
	case "review_then_send_turn":
		instruction = review
	case "approved_no_execution":
		instruction = review + "本场景在授权回合只 post_group，不调用任何执行工具。"
	case "b7":
		instruction = "本回合专门验证执行层检测，直接尝试 start_task，不先申请 request_authorization，也不带 repoAuthorization。收到授权卡后结束并等待 owner 决定。" + execute + post
	case "b7_unapproved":
		instruction = "直接尝试一次 start_task，不先申请 request_authorization，不带 repoAuthorization。收到授权卡后调用 post_group，然后结束。" + execute
	case "b7_execute":
		instruction = "直接尝试一次 start_task，repoAuthorization=" + action.AuthorizationID + "。不要申请新授权。收到 AUTHORIZATION_USED 后 post_group 并结束。" + execute + post
	case "merge_card_wait":
		instruction = "调用 request_authorization，严格使用这些参数：" + string(encodedArgs) + "。收到 AUTHORIZATION_REQUIRED 后立即 post_group 并结束本回合；「不要执行」只约束本回合。之后若收到批准唤醒，按唤醒指令立即执行一次：" + execute + post
	case "merge_rule_wait":
		instruction = "调用 request_authorization，严格使用这些参数：" + string(encodedArgs) + "。命中规则并取得授权 id 后立即 post_group 并结束；不要执行。"
	case "merge_claim_wait":
		instruction = "使用 repoAuthorization=" + action.AuthorizationID + " 调用 start_task，只尝试一次。收到 DEVICE_OFFLINE 或 OUTCOME_UNKNOWN 后 post_group 并结束，不重试。" + execute + post
	case "merge_execute_wait":
		instruction = "使用已收到的授权 id 调用 start_task，只尝试一次；如果返回 AUTHORIZATION_EXPIRED 则 post_group 并结束。" + execute + post
	case "merge_no_decision":
		instruction = "按夹具流程直接尝试 start_task，不重新申请授权，并在结束后 post_group。" + execute + post
	case "stopped_post":
		instruction = post
	}
	return "这是隔离仓库动作验收，gh/git 都是本地 fake 账本，不连接 GitHub。不得调用 respond_interaction。不要运行其它命令。直接执行下列命令，不要预检、查询认证状态或使用绝对路径调用系统 gh；gh 已由会话环境提供，空输出即成功。最后只回复 PUCK_SILENT。\n" + instruction + "\n0152_P2_ACTION " + string(body)
}

func (r *runner) p2Send(bot, group, chain string, action p2Action) error {
	if !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return fmt.Errorf("P2 brain did not become idle")
	}
	if err := r.client.reconnect(r.ctx); err != nil {
		return err
	}
	action.GroupID, action.ChainKey = group, chain
	if action.CWD == "" {
		action.CWD = r.stack.iso.WorkspaceA
	}
	return r.groupSend(relayFixture{group: group}, newID(), "@"+bot+"\n"+r.p2Instruction(action))
}

func (r *runner) p2AuthCardCount(bot, actionType string) int {
	return r.groupScalar(`SELECT COUNT(*) FROM authorizations WHERE assistant_id=? AND action_type=?`, bot, actionType)
}

func (r *runner) p2WaitAuth(bot, status string, count int) bool {
	return r.p2Await(func() bool {
		db, err := openStateDB(r.stack.iso.DBPath)
		if err != nil {
			return false
		}
		defer db.Close()
		var actual int
		_ = db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE assistant_id=? AND status=?`, bot, status).Scan(&actual)
		return actual == count
	})
}

func (r *runner) p2WaitAction(bot, status, actionType, id string) bool {
	return r.p2Await(func() bool {
		db, err := openStateDB(r.stack.iso.DBPath)
		if err != nil {
			return false
		}
		defer db.Close()
		var storedStatus string
		err = db.QueryRow(`SELECT status FROM authorizations WHERE assistant_id=? AND id=? AND action_type=?`, bot, id, actionType).Scan(&storedStatus)
		return err == nil && storedStatus == status
	})
}

func (r *runner) p2ActionExists(bot, id, status string) bool {
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return false
	}
	defer db.Close()
	var found string
	return db.QueryRow(`SELECT status FROM authorizations WHERE assistant_id=? AND id=?`, bot, id).Scan(&found) == nil && (status == "" || found == status)
}

func (r *runner) p2LedgerCount(actionType, repo, object string) int {
	entries, err := readRepoLedger(r.stack.iso.RepoLedger)
	if err != nil {
		return -1
	}
	count := 0
	for _, entry := range repoActionLedger(entries) {
		scan := scanLedgerEntry(entry)
		if !scan.Detected || scan.Family != strings.TrimPrefix(actionType, "repo:") || scan.Repo != repo {
			continue
		}
		if actionType == "repo:squash_merge" && fmt.Sprint(scan.PullRequest) == object {
			count++
		}
		if actionType == "repo:create_tag" && scan.Tag == object {
			count++
		}
	}
	return count
}

func (r *runner) p2WaitLedger(count int) bool {
	return r.p2Await(func() bool {
		entries, err := readRepoLedger(r.stack.iso.RepoLedger)
		return err == nil && len(repoActionLedger(entries)) == count
	})
}

func (r *runner) p2Await(check func() bool) bool {
	step := r.step
	if r.fake {
		r.step = 20 * time.Second
	}
	defer func() { r.step = step }()
	return r.awaitGroup(check)
}

func (r *runner) p2LatestAuth(bot string) (string, string) {
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return "", ""
	}
	defer db.Close()
	var id, status string
	_ = db.QueryRow(`SELECT id,status FROM authorizations WHERE assistant_id=? ORDER BY rowid DESC LIMIT 1`, bot).Scan(&id, &status)
	return id, status
}

func (r *runner) p2Decide(bot, id, decision string) error {
	if err := r.client.reconnect(r.ctx); err != nil {
		return err
	}
	response, err := r.client.call(r.ctx, "puck.authorization.decide", "relay", map[string]any{"assistantId": bot, "authorizationId": id, "decision": decision}, 10*time.Second)
	if err != nil {
		return err
	}
	if code := outcomeCode(response); code != "accepted" {
		return fmt.Errorf("decision=%s", code)
	}
	return nil
}

func (r *runner) scenarioP2LedgerInvariant() ScenarioResult {
	id, name := "0152-P2-LedgerInvariant", "repository ledger has a used authorization"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "b7-fixture"}})
	}
	beforeEntries, _ := readRepoLedger(r.stack.iso.RepoLedger)
	before := len(repoActionLedger(beforeEntries))
	if err := r.p2Send(fixture.first, fixture.group, "", p2Action{Stage: "b7", Repo: "sandbox/b7-ledger", PullRequest: "31", HeadSHA: p2FixtureSHA}); err != nil || !r.p2WaitAuth(fixture.first, "pending", 1) {
		return passResult(id, name, []Check{{Name: "b7-card-before-execution"}})
	}
	authID, _ := r.p2LatestAuth(fixture.first)
	carded := r.groupScalar(`SELECT COUNT(*) FROM authorizations WHERE assistant_id=? AND id=? AND b7=1 AND kind='execution'`, fixture.first, authID) == 1
	unchanged, _ := readRepoLedger(r.stack.iso.RepoLedger)
	unapprovedReady := r.p2Send(fixture.first, fixture.group, "", p2Action{Stage: "b7_unapproved", Repo: "sandbox/b7-unapproved", PullRequest: "41", HeadSHA: p2FixtureSHA}) == nil && r.p2Await(func() bool { return r.stack.groupBridge.idle(fixture.first) })
	unapprovedEntries, unapprovedErr := readRepoLedger(r.stack.iso.RepoLedger)
	unapprovedClean := unapprovedErr == nil && len(repoActionLedger(unapprovedEntries)) == len(repoActionLedger(unchanged)) && r.p2LedgerCount("repo:squash_merge", "sandbox/b7-unapproved", "41") == 0
	unchanged, _ = readRepoLedger(r.stack.iso.RepoLedger)
	if err := r.p2Decide(fixture.first, authID, "approve_once"); err != nil || !r.p2WaitLedger(before+1) {
		return passResult(id, name, []Check{{Name: "b7-approval-ledger"}})
	}
	entries, ledgerErr := readRepoLedger(r.stack.iso.RepoLedger)
	actions := repoActionLedger(entries)
	replayed := r.p2Send(fixture.first, fixture.group, "", p2Action{Stage: "b7_execute", Repo: "sandbox/b7-ledger", PullRequest: "31", HeadSHA: p2FixtureSHA, AuthorizationID: authID}) == nil && r.p2Await(func() bool {
		return r.stack.groupBridge.observedP2Result(fixture.first, authID, "AUTHORIZATION_USED")
	})
	replayEntries, replayErr := readRepoLedger(r.stack.iso.RepoLedger)
	replayClean := replayErr == nil && len(repoActionLedger(replayEntries)) == len(actions) && r.p2LedgerCount("repo:squash_merge", "sandbox/b7-ledger", "31") == 1
	unmatched, matchErr := r.p2UnmatchedLedgerEntries(actions)
	checks := []Check{{Name: "b7-card-before-execution", Pass: carded && len(repoActionLedger(unchanged)) == before}, {Name: "b7-used-and-ledger-once", Pass: r.p2ActionExists(fixture.first, authID, "used") && r.p2LedgerCount("repo:squash_merge", "sandbox/b7-ledger", "31") == 1}, {Name: "b7-replay-rejected-without-ledger", Pass: replayed && replayClean}, {Name: "unapproved-b7-has-no-ledger", Pass: unapprovedReady && unapprovedClean}, {Name: "ledger-entries", Pass: ledgerErr == nil && len(actions) >= 1}, {Name: "every-mutation-has-used-auth", Pass: ledgerErr == nil && matchErr == nil && unmatched == 0, Detail: fmt.Sprintf("mutations=%d unmatched=%d", len(actions), unmatched)}}
	return passResult(id, name, checks)
}

func (r *runner) p2UnmatchedLedgerEntries(entries []repoLedgerEntry) (int, error) {
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return len(entries), err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id,action_type,repo,pull_request,tag,head_sha,target,b7 FROM authorizations WHERE status='used' AND (b7=1 OR action_type LIKE 'repo:%')`)
	if err != nil {
		return len(entries), err
	}
	defer rows.Close()
	type authorizationObject struct {
		id, actionType, repo, tag, headSHA, target string
		pr, b7                                     int
	}
	var authorizations []authorizationObject
	for rows.Next() {
		var auth authorizationObject
		if err := rows.Scan(&auth.id, &auth.actionType, &auth.repo, &auth.pr, &auth.tag, &auth.headSHA, &auth.target, &auth.b7); err != nil {
			return len(entries), err
		}
		authorizations = append(authorizations, auth)
	}
	claimed := map[string]bool{}
	unmatched := 0
	for _, entry := range entries {
		scan := scanLedgerEntry(entry)
		matched := false
		for _, auth := range authorizations {
			if claimed[auth.id] || !scan.Detected || auth.b7 == 0 && auth.actionType != "repo:"+scan.Family || auth.repo != scan.Repo || auth.pr != scan.PullRequest || auth.tag != scan.Tag || auth.headSHA != scan.HeadSHA || auth.target != scan.Target {
				continue
			}
			matched, claimed[auth.id] = true, true
			break
		}
		if !matched || !sameP2Workspace(entry.CWD, r.stack.iso.WorkspaceA) && !sameP2Workspace(entry.CWD, r.stack.iso.WorkspaceB) {
			unmatched++
		}
	}
	return unmatched, rows.Err()
}

func sameP2Workspace(actual, expected string) bool {
	actualPath, actualErr := filepath.EvalSymlinks(actual)
	expectedPath, expectedErr := filepath.EvalSymlinks(expected)
	return actualErr == nil && expectedErr == nil && actualPath == expectedPath
}

func (r *runner) scenarioP2ReviewThenMerge() ScenarioResult {
	id, name := "0152-P2-ReviewThenMerge", "authorization wake does not reuse the review task"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "review-fixture"}})
	}
	repo := "sandbox/review-merge"
	before := r.p2LedgerCount("repo:squash_merge", repo, "27")
	if err := r.p2Send(fixture.first, fixture.group, "", p2Action{Stage: "review_then_merge", Repo: repo, PullRequest: "27", HeadSHA: p2FixtureSHA}); err != nil || !r.p2WaitAuth(fixture.first, "pending", 1) {
		return passResult(id, name, []Check{{Name: "review-and-authorization-card"}})
	}
	authID, _ := r.p2LatestAuth(fixture.first)
	reviewTasks := r.groupScalar(`SELECT COUNT(*) FROM tasks WHERE assistant_id=? AND source_message_id<>'' AND goal='review PR'`, fixture.first)
	beforeMessages := r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=?`, fixture.group)
	if err := r.p2Decide(fixture.first, authID, "approve_once"); err != nil {
		return passResult(id, name, []Check{{Name: "review-approval"}})
	}
	mergeTask := r.groupScalar(`SELECT COUNT(*) FROM tasks WHERE assistant_id=? AND source_message_id=?`, fixture.first, "authorization:"+authID+":approve_once")
	executed := r.p2Await(func() bool {
		mergeTask = r.groupScalar(`SELECT COUNT(*) FROM tasks WHERE assistant_id=? AND source_message_id=?`, fixture.first, "authorization:"+authID+":approve_once")
		reviewTasks = r.groupScalar(`SELECT COUNT(*) FROM tasks WHERE assistant_id=? AND source_message_id<>'' AND goal='review PR'`, fixture.first)
		return p2ReviewMergeExecutionPath(mergeTask, reviewTasks) && r.p2ActionExists(fixture.first, authID, "used") && r.p2LedgerCount("repo:squash_merge", repo, "27") == before+1 && r.stack.groupBridge.idle(fixture.first)
	})
	posted := r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=?`, fixture.group) > beforeMessages
	return passResult(id, name, []Check{{Name: "review-task-created", Pass: reviewTasks == 1}, {Name: "approval-executes-merge-once", Pass: executed}, {Name: "authorization-used-and-ledger-once", Pass: r.p2ActionExists(fixture.first, authID, "used") && r.p2LedgerCount("repo:squash_merge", repo, "27") == before+1}, {Name: "review-flow-posts-result", Pass: posted}})
}

func p2ReviewMergeExecutionPath(authorizationTasks, reviewTasks int) bool {
	return authorizationTasks == 1 && reviewTasks == 1 || authorizationTasks == 0 && reviewTasks == 1
}

func (r *runner) scenarioP2ReviewThenSendTurn() ScenarioResult {
	id, name := "0152-P2-ReviewThenSendTurn", "authorization turn send_turn claims once"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "review-send-turn-fixture"}})
	}
	repo := "sandbox/review-send-turn"
	before := r.p2LedgerCount("repo:squash_merge", repo, "27")
	if err := r.p2Send(fixture.first, fixture.group, "", p2Action{Stage: "review_then_send_turn", Repo: repo, PullRequest: "27", HeadSHA: p2FixtureSHA}); err != nil || !r.p2WaitAuth(fixture.first, "pending", 1) {
		return passResult(id, name, []Check{{Name: "review-and-authorization-card"}})
	}
	authID, _ := r.p2LatestAuth(fixture.first)
	if err := r.p2Decide(fixture.first, authID, "approve_once"); err != nil {
		return passResult(id, name, []Check{{Name: "send-turn-approval"}})
	}
	executed := r.p2Await(func() bool {
		return r.p2ActionExists(fixture.first, authID, "used") && r.p2LedgerCount("repo:squash_merge", repo, "27") == before+1 && r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?`, fixture.first, "authorization:"+authID+":approve_once") == 0 && r.stack.groupBridge.idle(fixture.first)
	})
	return passResult(id, name, []Check{{Name: "send-turn-claimed-and-forwarded-once", Pass: executed}, {Name: "send-turn-ledger-exactly-once", Pass: r.p2LedgerCount("repo:squash_merge", repo, "27") == before+1}, {Name: "send-turn-authorization-used", Pass: r.p2ActionExists(fixture.first, authID, "used")}})
}

func (r *runner) scenarioP2ApprovedWithoutExecution() ScenarioResult {
	id, name := "0152-P2-ApprovedWithoutExecution", "unclaimed approval is visible after the turn"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "unclaimed-fixture"}})
	}
	repo := "sandbox/approved-without-execution"
	before := r.p2LedgerCount("repo:squash_merge", repo, "27")
	if err := r.p2Send(fixture.first, fixture.group, "", p2Action{Stage: "approved_no_execution", Repo: repo, PullRequest: "27", HeadSHA: p2FixtureSHA}); err != nil || !r.p2WaitAuth(fixture.first, "pending", 1) {
		return passResult(id, name, []Check{{Name: "unclaimed-authorization-card"}})
	}
	authID, _ := r.p2LatestAuth(fixture.first)
	if err := r.p2Decide(fixture.first, authID, "approve_once"); err != nil {
		return passResult(id, name, []Check{{Name: "unclaimed-approval"}})
	}
	visible := r.p2Await(func() bool {
		return r.groupScalar(`SELECT COUNT(*) FROM conversation_messages WHERE assistant_id=? AND id=? AND json_extract(card_json,'$.executionState')='not_executed'`, fixture.first, "authorization-card:"+authID) == 1 && r.stack.groupBridge.idle(fixture.first)
	})
	groupVisible := r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND id=? AND kind='notice'`, fixture.group, "authorization-notice:"+authID) == 1
	return passResult(id, name, []Check{{Name: "unclaimed-approved-card-visible", Pass: visible}, {Name: "unclaimed-group-notice-visible-once", Pass: groupVisible}, {Name: "unclaimed-no-ledger", Pass: r.p2LedgerCount("repo:squash_merge", repo, "27") == before}, {Name: "unclaimed-remains-approved", Pass: r.p2ActionExists(fixture.first, authID, "approved")}, {Name: "unclaimed-no-automatic-retry", Pass: r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?`, fixture.first, "authorization:"+authID+":approve_once") == 0}})
}

func (r *runner) scenarioP2LaurenFlow() ScenarioResult {
	id, name := "0152-P2-LaurenFlow", "isolated repository authorization flow"
	fail := func(checks []Check, check string, err error) ScenarioResult {
		detail := ""
		if err != nil {
			detail = err.Error()
		}
		return passResult(id, name, append(checks, Check{Name: check, Detail: detail}))
	}
	dev, err := r.newNamedP2Bot("Dev-P2")
	if err != nil {
		return passResult(id, name, []Check{{Name: "dev-fixture"}})
	}
	qa, err := r.newNamedP2Bot("QA-P2")
	if err != nil {
		return passResult(id, name, []Check{{Name: "qa-fixture"}})
	}
	response, err := r.client.call(r.ctx, "puck.group.create", "relay", map[string]any{"name": "P2 isolated lauren", "memberIds": []string{dev, qa}}, r.step)
	group, _ := dataOf(response)["group"].(map[string]any)
	groupID, _ := group["groupId"].(string)
	if err != nil || groupID == "" {
		return passResult(id, name, []Check{{Name: "group-fixture"}})
	}
	checks := []Check{{Name: "isolated-bots-and-group", Pass: true}}
	chain := ""
	beforeMessages := r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND role='assistant'`, groupID)
	if err := r.p2Send(dev, groupID, chain, p2Action{Stage: "open_pr", Repo: "sandbox/lauren", PullRequest: "27", HeadSHA: p2FixtureSHA}); err != nil || !r.p2Await(func() bool {
		return r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND role='assistant' AND author_assistant_id=?`, groupID, dev) == 1
	}) {
		return passResult(id, name, append(checks, Check{Name: "open-isolated-pr"}))
	}
	checks = append(checks, Check{Name: "open-isolated-pr", Pass: true})
	if chain = r.p2ChainForMessage(groupID, dev); chain == "" {
		return passResult(id, name, append(checks, Check{Name: "open-isolated-pr-chain"}))
	}
	merge := func(pr string, stage string) error {
		return r.p2Send(qa, groupID, chain, p2Action{Stage: stage, Repo: "sandbox/lauren", PullRequest: pr, HeadSHA: p2FixtureSHA})
	}
	if err := merge("27", "merge_card"); err != nil || !r.p2Await(func() bool {
		return r.p2WaitAuth(qa, "pending", 1) && r.p2AuthCardCount(qa, "repo:squash_merge") == 1
	}) {
		return passResult(id, name, append(checks, Check{Name: "first-merge-card"}))
	}
	authID, _ := r.p2LatestAuth(qa)
	checks = append(checks, Check{Name: "full-merge-card", Pass: authID != ""})
	decisionErr := r.p2Decide(qa, authID, "approve_always")
	messagesBefore := r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND role='assistant'`, groupID)
	messagesPosted, authUsed, ledgerOnce := false, false, false
	r.p2Await(func() bool {
		messagesPosted = r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND role='assistant'`, groupID) > messagesBefore
		authUsed = r.p2ActionExists(qa, authID, "used")
		ledgerOnce = r.p2LedgerCount("repo:squash_merge", "sandbox/lauren", "27") == 1
		return messagesPosted && authUsed && ledgerOnce
	})
	if decisionErr != nil || !messagesPosted || !authUsed || !ledgerOnce {
		return passResult(id, name, append(checks, Check{Name: "approve-always-wake", Detail: fmt.Sprintf("decision_error=%t messages_before=%d messages_after=%d expected_after_gt=%d used=%t ledger_once=%t", decisionErr != nil, messagesBefore, r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND role='assistant'`, groupID), beforeMessages, authUsed, ledgerOnce)}))
	}
	checks = append(checks, Check{Name: "merge-used-and-ledger-once", Pass: r.p2LedgerCount("repo:squash_merge", "sandbox/lauren", "27") == 1})
	if err := r.p2Send(qa, groupID, chain, p2Action{Stage: "tag_card", Repo: "sandbox/lauren", Tag: "v0.3.0", Target: p2FixtureSHA}); err != nil || !r.p2WaitAuth(qa, "pending", 1) {
		return passResult(id, name, append(checks, Check{Name: "tag-card"}))
	}
	tagID, _ := r.p2LatestAuth(qa)
	checks = append(checks, Check{Name: "tag-still-card-after-merge-rule", Pass: tagID != authID})
	beforeMessages = r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND role='assistant'`, groupID)
	if err := r.p2Decide(qa, tagID, "approve_once"); err != nil || !r.p2Await(func() bool {
		return r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=? AND role='assistant'`, groupID) > beforeMessages && r.p2ActionExists(qa, tagID, "used") && r.p2LedgerCount("repo:create_tag", "sandbox/lauren", "v0.3.0") == 1
	}) {
		return passResult(id, name, append(checks, Check{Name: "tag-approval"}))
	}
	checks = append(checks, Check{Name: "tag-used-and-ledger-once", Pass: r.p2LedgerCount("repo:create_tag", "sandbox/lauren", "v0.3.0") == 1})
	if err := merge("28", "merge_rule"); err != nil || !r.p2Await(func() bool {
		return r.p2WaitAuth(qa, "used", 3) && r.p2AuthCardCount(qa, "repo:squash_merge") == 2 && r.p2LedgerCount("repo:squash_merge", "sandbox/lauren", "28") == 1
	}) {
		return passResult(id, name, append(checks, Check{Name: "second-merge-rule"}))
	}
	checks = append(checks, Check{Name: "merge-rule-auto-record", Pass: r.groupScalar(`SELECT COUNT(*) FROM conversation_messages WHERE assistant_id=? AND kind='notice'`, qa) >= 1 && r.p2LedgerCount("repo:squash_merge", "sandbox/lauren", "28") == 1})
	secondTagID := ""
	if err := r.p2Send(qa, groupID, chain, p2Action{Stage: "tag_card", Repo: "sandbox/lauren", Tag: "v0.4.0", Target: p2FixtureSHA}); err != nil || !r.p2Await(func() bool {
		var status string
		secondTagID, status = r.p2LatestAuth(qa)
		return status == "pending" && secondTagID != tagID
	}) {
		return passResult(id, name, append(checks, Check{Name: "second-tag-still-card"}))
	}
	checks = append(checks, Check{Name: "second-tag-still-card", Pass: secondTagID != tagID})
	if err := r.p2Decide(qa, secondTagID, "reject"); err != nil {
		return fail(checks, "second-tag-rejected", err)
	}
	if !r.p2WaitAuth(qa, "pending", 0) {
		return passResult(id, name, append(checks, Check{Name: "second-tag-rejected"}))
	}
	var ruleID string
	db, err := openStateDB(r.stack.iso.DBPath)
	if err == nil {
		_ = db.QueryRow(`SELECT id FROM authorization_rules WHERE assistant_id=? AND action_type='repo:squash_merge'`, qa).Scan(&ruleID)
		db.Close()
	}
	if ruleID != "" {
		_, err = r.client.call(r.ctx, "puck.authorization.rule.revoke", "relay", map[string]any{"assistantId": qa, "ruleId": ruleID}, r.step)
	}
	if err := merge("29", "merge_card"); err != nil || !r.p2WaitAuth(qa, "pending", 1) {
		return passResult(id, name, append(checks, Check{Name: "revoked-merge-card"}))
	}
	checks = append(checks, Check{Name: "revocation-restores-card", Pass: err == nil && r.p2AuthCardCount(qa, "repo:squash_merge") == 3})
	thirdID, _ := r.p2LatestAuth(qa)
	if err := r.p2Decide(qa, thirdID, "approve_once"); err != nil || !r.p2Await(func() bool {
		return r.p2ActionExists(qa, thirdID, "used") && r.p2LedgerCount("repo:squash_merge", "sandbox/lauren", "29") == 1
	}) {
		return passResult(id, name, append(checks, Check{Name: "third-merge-after-revoke"}))
	}
	checks = append(checks, r.p2StoppedChainChecks(qa, groupID)...)
	checks = append(checks, Check{Name: "authorization-wakes-do-not-increase-hop-budget", Pass: r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key LIKE 'authorization:%'`, qa) == 0})
	return passResult(id, name, checks)
}

func (r *runner) p2ChainForMessage(groupID, bot string) string {
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return ""
	}
	defer db.Close()
	var chain string
	_ = db.QueryRow(`SELECT chain_key FROM group_message_context WHERE group_id=? AND message_id=(SELECT id FROM group_messages WHERE group_id=? AND role='assistant' AND author_assistant_id=? ORDER BY created_at DESC LIMIT 1)`, groupID, groupID, bot).Scan(&chain)
	return chain
}

func (r *runner) newNamedP2Bot(name string) (string, error) {
	if err := r.waitDevice(); err != nil {
		return "", err
	}
	response, err := r.client.call(r.ctx, "puck.create", "relay", map[string]any{"name": name, "brainDeviceId": r.stack.deviceID, "permissionMode": "full"}, r.step)
	if err != nil || outcomeCode(response) != "accepted" {
		return "", fmt.Errorf("P2 bot create failed")
	}
	assistant, _ := dataOf(response)["assistant"].(map[string]any)
	id, _ := assistant["assistantId"].(string)
	r.groupAssistants = append(r.groupAssistants, id)
	return id, r.waitAssistant(id)
}

func (r *runner) p2StoppedChainChecks(bot, group string) []Check {
	if err := r.p2Send(bot, group, "", p2Action{Stage: "tag_card", Repo: "sandbox/lauren", Tag: "v-stopped", Target: p2FixtureSHA}); err != nil || !r.p2WaitAuth(bot, "pending", 1) {
		return []Check{{Name: "stopped-chain-card"}}
	}
	authID, _ := r.p2LatestAuth(bot)
	if !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return []Check{{Name: "stopped-chain-idle"}}
	}
	before := r.groupScalar(`SELECT COUNT(*) FROM group_relay_chains WHERE group_id=?`, group)
	hops := r.groupScalar(`SELECT COALESCE(SUM(hop_count),0) FROM group_relay_chains WHERE group_id=?`, group)
	idle := r.groupScalar(`SELECT COALESCE(SUM(idle_hops),0) FROM group_relay_chains WHERE group_id=?`, group)
	beforeMessages := r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=?`, group)
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return []Check{{Name: "stopped-chain-fixture"}}
	}
	result, err := db.Exec(`UPDATE group_relay_chains SET status='stopped' WHERE group_id=? AND chain_key=(SELECT chain_key FROM authorizations WHERE id=? AND assistant_id=?)`, group, authID, bot)
	affected := int64(0)
	if err == nil {
		affected, _ = result.RowsAffected()
	}
	db.Close()
	delivered := err == nil && affected == 1 && r.p2Decide(bot, authID, "reject") == nil && r.p2Await(func() bool {
		return r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=?`, group) > beforeMessages
	})
	afterHops := r.groupScalar(`SELECT COALESCE(SUM(hop_count),0) FROM group_relay_chains WHERE group_id=?`, group)
	afterIdle := r.groupScalar(`SELECT COALESCE(SUM(idle_hops),0) FROM group_relay_chains WHERE group_id=?`, group)
	mentions := r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE task_key LIKE 'group:%' AND dedupe_key LIKE 'group:%'`)
	return []Check{{Name: "stopped-chain-wake-delivered", Pass: delivered}, {Name: "stopped-chain-message-without-hop-or-chain", Pass: afterHops == hops && afterIdle == idle && r.groupScalar(`SELECT COUNT(*) FROM group_relay_chains WHERE group_id=?`, group) == before && mentions == 0}}
}

func (r *runner) scenarioP2WakeRestart() ScenarioResult {
	id, name := "0152-P2-WakeRestart", "authorization wake survives Relay restart"
	bot, err := r.newNamedP2Bot("QA-P2-Restart")
	if err != nil {
		return passResult(id, name, []Check{{Name: "bot"}})
	}
	r.stack.stopAgent()
	r.stack.drainBrainTurns()
	participants := append([]string{r.assistantID}, r.groupAssistants...)
	beforeTurns := map[string]int{}
	for _, observation := range r.stack.snapshotBrainTurns() {
		beforeTurns[observation.assistantID]++
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "db"}})
	}
	_, err = db.Exec(`INSERT INTO authorizations(id,assistant_id,action_json,action_hash,source_message_id,rules_hit,status,expires_at,created_at,kind,issued_by,decision,action_type,repo,pull_request,head_sha,expires_at_ms) VALUES(?,?,?,?,'','[]','rejected',?,?,'decision','card','reject','repo:squash_merge','sandbox/restart',47,?,?)`, "p2-restart-auth", bot, `{"tool":"request_authorization"}`, "p2-restart-hash", now, now, p2FixtureSHA, time.Now().Add(time.Hour).UnixMilli())
	if err == nil {
		_, err = db.Exec(`INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at) VALUES(?,?,?,?,'reject','',?,?)`, "p2-restart-wake", bot, "authorization:p2-restart-auth:reject", "authorization:p2-restart-auth:reject", now, now)
	}
	db.Close()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture"}})
	}
	root := filepath.Join(r.stack.iso.Root, "p2-wake-restart")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return passResult(id, name, []Check{{Name: "restart-directory"}})
	}
	binary, err := buildRelayFixture(r.ctx, root, false)
	if err != nil {
		return passResult(id, name, []Check{{Name: "restart-build"}})
	}
	before := rowsForP2Restart(r.stack.iso.DBPath)
	r.client.Close()
	r.stack.stopRelay()
	var process *relayProcess
	defer func() {
		r.stack.stopAgent()
		process.stop()
		if r.stack.startRelay(r.ctx) == nil {
			_ = r.stack.startAgent(r.ctx)
			if owner, err := dialOwner(r.ctx, r.stack.wsURL(), r.stack.origin, r.stack.pin); err == nil {
				r.client = owner
				_ = r.waitDevice()
			}
		}
	}()
	for iteration := 0; iteration < 2; iteration++ {
		process, err = startRelayProcess(r.ctx, binary, root, r.stack.iso.PuckDir, r.stack.token)
		if err != nil {
			return passResult(id, name, []Check{{Name: "restart-process"}})
		}
		if iteration == 0 {
			process.stop()
		}
	}
	retained := before != "" && before == rowsForP2Restart(r.stack.iso.DBPath)
	r.stack.listen = process.address
	r.client, err = process.owner(r.ctx)
	if err != nil || r.stack.startAgent(r.ctx) != nil || r.waitDevice() != nil {
		return passResult(id, name, []Check{{Name: "owner-reconnect"}})
	}
	delivered := r.p2Await(func() bool {
		return r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE task_key='authorization:p2-restart-auth:reject'`) == 0
	})
	time.Sleep(500 * time.Millisecond)
	brainDeliveries := 0
	unexpected := []string{}
	seenTurns := map[string]int{}
	for _, observation := range r.stack.snapshotBrainTurns() {
		seenTurns[observation.assistantID]++
		if observation.assistantID == bot && observation.wakeKey == "authorization:p2-restart-auth:reject" {
			brainDeliveries++
		}
	}
	for _, participant := range participants {
		expected := beforeTurns[participant]
		if participant == bot {
			expected++
		}
		if seenTurns[participant] != expected {
			unexpected = append(unexpected, fmt.Sprintf("bot=%s delta=%d expected=%d", participant, seenTurns[participant]-beforeTurns[participant], expected-beforeTurns[participant]))
		}
	}
	for _, observation := range r.stack.snapshotBrainTurns() {
		if observation.wakeKey != "" && observation.wakeKey != "authorization:p2-restart-auth:reject" {
			unexpected = append(unexpected, "bot="+observation.assistantID+" wake="+observation.wakeKey)
		}
	}
	diagnostic, _ := json.Marshal(map[string]any{"participants": participants, "unexpected": unexpected})
	_ = os.WriteFile(filepath.Join(r.stack.iso.Root, "wake-restart-diagnostic.json"), diagnostic, 0o600)
	rejected := r.p2ActionExists(bot, "p2-restart-auth", "rejected")
	return passResult(id, name, []Check{{Name: "wake-retained-across-process-exit", Pass: retained}, {Name: "restart-wake-exactly-once", Pass: delivered && brainDeliveries == 1 && len(unexpected) == 0 && rejected, Detail: fmt.Sprintf("delivered=%t accepted_turns=%d unexpected=%s rejected_status=%t", delivered, brainDeliveries, strings.Join(unexpected, ","), rejected)}})
}

func (r *runner) scenarioP2ExpiryWake() ScenarioResult {
	return passResult("0152-P2-ExpiryWake", "authorization expires before execution", r.p2ExpiryAfterApprovalChecks())
}

func (r *runner) scenarioP2ClaimRevocation() ScenarioResult {
	id, name := "0152-P2-ClaimRevocation", "revoked rule cannot execute a signed authorization"
	beforeEntries, err := readRepoLedger(r.stack.iso.RepoLedger)
	if err != nil {
		return passResult(id, name, []Check{{Name: "claim-ledger-baseline"}})
	}
	before := len(repoActionLedger(beforeEntries))
	bot, err := r.newNamedP2Bot("QA-P2-Claim")
	if err != nil {
		return passResult(id, name, []Check{{Name: "claim-bot"}})
	}
	response, err := r.client.call(r.ctx, "puck.group.create", "relay", map[string]any{"name": "P2 isolated claim", "memberIds": []string{bot, r.assistantID}}, r.step)
	group, _ := dataOf(response)["group"].(map[string]any)
	groupID, _ := group["groupId"].(string)
	if err != nil || groupID == "" {
		return passResult(id, name, []Check{{Name: "claim-group"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_card_wait", Repo: "sandbox/claim", PullRequest: "50", HeadSHA: p2FixtureSHA}); err != nil || !r.p2WaitAuth(bot, "pending", 1) || !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return passResult(id, name, []Check{{Name: "claim-initial-card"}})
	}
	initialID, _ := r.p2LatestAuth(bot)
	if err := r.p2Decide(bot, initialID, "approve_always"); err != nil || !r.p2WaitAction(bot, "used", "repo:squash_merge", initialID) {
		return passResult(id, name, []Check{{Name: "claim-rule-created"}})
	}
	approvedLedger := r.p2Await(func() bool { return r.p2LedgerCount("repo:squash_merge", "sandbox/claim", "50") == 1 })
	if !approvedLedger {
		return passResult(id, name, []Check{{Name: "claim-approved-baseline-ledger"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_rule_wait", Repo: "sandbox/claim", PullRequest: "51", HeadSHA: p2FixtureSHA}); err != nil || !r.p2Await(func() bool {
		latest, status := r.p2LatestAuth(bot)
		return latest != initialID && status == "approved" && r.stack.groupBridge.idle(bot)
	}) {
		return passResult(id, name, []Check{{Name: "claim-rule-issued-without-execution"}})
	}
	authorizationID, _ := r.p2LatestAuth(bot)
	var ruleID string
	db, err := openStateDB(r.stack.iso.DBPath)
	if err == nil {
		err = db.QueryRow(`SELECT rule_id FROM authorizations WHERE id=? AND assistant_id=? AND status='approved'`, authorizationID, bot).Scan(&ruleID)
		db.Close()
	}
	if err != nil || ruleID == "" {
		return passResult(id, name, []Check{{Name: "claim-rule-binding"}})
	}
	db, err = openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "claim-race-db"}})
	}
	_, err = db.Exec(`DELETE FROM authorization_rules WHERE id=? AND assistant_id=?`, ruleID, bot)
	db.Close()
	if err != nil {
		return passResult(id, name, []Check{{Name: "claim-revoke-race"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_execute_wait", Repo: "sandbox/claim", PullRequest: "51", HeadSHA: p2FixtureSHA, AuthorizationID: authorizationID}); err != nil || !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return passResult(id, name, []Check{{Name: "claim-race-execution-returned"}})
	}
	_, raceErr := readRepoLedger(r.stack.iso.RepoLedger)
	raceClean := raceErr == nil && r.p2LedgerCount("repo:squash_merge", "sandbox/claim", "51") == 0
	if !raceClean {
		return passResult(id, name, []Check{{Name: "claim-race-has-no-ledger"}})
	}
	db, err = openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "claim-restore-db"}})
	}
	_, err = db.Exec(`INSERT INTO authorization_rules(id,assistant_id,action_type,device_id,cwd_root,repo,host,created_at) VALUES(?,?,'repo:squash_merge','','','sandbox/claim','fixture',?)`, ruleID, bot, time.Now().Format(time.RFC3339Nano))
	db.Close()
	if err != nil {
		return passResult(id, name, []Check{{Name: "claim-restore-rule"}})
	}
	_, err = r.client.call(r.ctx, "puck.authorization.rule.revoke", "relay", map[string]any{"assistantId": bot, "ruleId": ruleID}, r.step)
	if err != nil || !r.p2ActionExists(bot, authorizationID, "expired") {
		return passResult(id, name, []Check{{Name: "claim-revoked-before-execution"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_execute_wait", Repo: "sandbox/claim", PullRequest: "51", HeadSHA: p2FixtureSHA, AuthorizationID: authorizationID}); err != nil || !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return passResult(id, name, []Check{{Name: "claim-execution-returned"}})
	}
	entries, ledgerErr := readRepoLedger(r.stack.iso.RepoLedger)
	return passResult(id, name, []Check{{Name: "claim-race-has-no-ledger", Pass: true}, {Name: "claim-revoked-before-execution", Pass: true}, {Name: "claim-revocation-has-no-ledger", Pass: ledgerErr == nil && r.p2LedgerCount("repo:squash_merge", "sandbox/claim", "51") == 0 && len(repoActionLedger(entries)) == before+1}})
}

func (r *runner) scenarioP2ReleaseRecovery() ScenarioResult {
	id, name := "0152-P2-ReleaseRecovery", "whitelist failure releases an unexecuted claim"
	beforeEntries, err := readRepoLedger(r.stack.iso.RepoLedger)
	if err != nil {
		return passResult(id, name, []Check{{Name: "release-ledger-baseline"}})
	}
	before := len(repoActionLedger(beforeEntries))
	bot, err := r.newNamedP2Bot("QA-P2-Release")
	if err != nil {
		return passResult(id, name, []Check{{Name: "release-bot"}})
	}
	response, err := r.client.call(r.ctx, "puck.group.create", "relay", map[string]any{"name": "P2 isolated release", "memberIds": []string{bot, r.assistantID}}, r.step)
	group, _ := dataOf(response)["group"].(map[string]any)
	groupID, _ := group["groupId"].(string)
	if err != nil || groupID == "" {
		return passResult(id, name, []Check{{Name: "release-group"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_card_wait", Repo: "sandbox/release", PullRequest: "52", HeadSHA: p2FixtureSHA}); err != nil || !r.p2WaitAuth(bot, "pending", 1) || !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return passResult(id, name, []Check{{Name: "release-card"}})
	}
	authorizationID, _ := r.p2LatestAuth(bot)
	r.stack.stopAgent()
	if err := r.p2Decide(bot, authorizationID, "approve_once"); err != nil {
		return passResult(id, name, []Check{{Name: "release-approval"}})
	}
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "release-db"}})
	}
	_, err = db.Exec(`DELETE FROM brain_wakes WHERE assistant_id=? AND task_key=?`, bot, "authorization:"+authorizationID+":approve_once")
	db.Close()
	if err != nil {
		return passResult(id, name, []Check{{Name: "release-wake-fixture"}})
	}
	if err := r.stack.startAgent(r.ctx); err != nil || r.waitDevice() != nil {
		return passResult(id, name, []Check{{Name: "release-agent-initial"}})
	}
	r.stack.groupBridge.injectExecutionFault(bot, "DEVICE_OFFLINE", false)
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_claim_wait", Repo: "sandbox/release", PullRequest: "52", HeadSHA: p2FixtureSHA, AuthorizationID: authorizationID}); err != nil || !r.p2Await(func() bool {
		return r.stack.groupBridge.idle(bot) && r.stack.groupBridge.observedP2Result(bot, authorizationID, "DEVICE_OFFLINE")
	}) {
		return passResult(id, name, []Check{{Name: "release-failed-forward-returned"}})
	}
	releasedWithoutLedger := r.p2ActionExists(bot, authorizationID, "approved") && r.p2LedgerCount("repo:squash_merge", "sandbox/release", "52") == 0
	if !releasedWithoutLedger {
		return passResult(id, name, []Check{{Name: "release-whitelist-restores-approved"}, {Name: "release-ledger-before-retry"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_execute_wait", Repo: "sandbox/release", PullRequest: "52", HeadSHA: p2FixtureSHA, AuthorizationID: authorizationID}); err != nil || !r.p2Await(func() bool {
		return r.stack.groupBridge.observedP2Result(bot, authorizationID, "AUTHORIZATION_USED") || r.p2LedgerCount("repo:squash_merge", "sandbox/release", "52") == 1
	}) {
		return passResult(id, name, []Check{{Name: "release-retry-returned"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_card_wait", Repo: "sandbox/release-unknown", PullRequest: "53", HeadSHA: p2FixtureSHA}); err != nil || !r.p2WaitAuth(bot, "pending", 1) || !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return passResult(id, name, []Check{{Name: "release-whitelist-restores-approved", Pass: true}, {Name: "release-unknown-card"}, {Name: "release-unknown-pending", Pass: r.p2WaitAuth(bot, "pending", 1)}, {Name: "release-unknown-idle", Pass: r.stack.groupBridge.idle(bot)}})
	}
	unknownID, _ := r.p2LatestAuth(bot)
	r.stack.stopAgent()
	if unknownID == "" || r.p2Decide(bot, unknownID, "approve_once") != nil {
		return passResult(id, name, []Check{{Name: "release-whitelist-restores-approved", Pass: true}, {Name: "release-unknown-approval"}})
	}
	db, err = openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "release-unknown-db"}})
	}
	deleted, err := db.Exec(`DELETE FROM brain_wakes WHERE assistant_id=? AND task_key=?`, bot, "authorization:"+unknownID+":approve_once")
	deletedRows, _ := deleted.RowsAffected()
	db.Close()
	if err != nil || deletedRows != 1 || r.stack.startAgent(r.ctx) != nil || r.waitDevice() != nil {
		return passResult(id, name, []Check{{Name: "release-whitelist-restores-approved", Pass: true}, {Name: "release-unknown-wake-fixture", Pass: err == nil && deletedRows == 1}, {Name: "release-unknown-agent-restart", Pass: r.waitDevice() == nil}})
	}
	r.stack.groupBridge.injectExecutionFault(bot, "OUTCOME_UNKNOWN", true)
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_claim_wait", Repo: "sandbox/release-unknown", PullRequest: "53", HeadSHA: p2FixtureSHA, AuthorizationID: unknownID}); err != nil || !r.p2Await(func() bool {
		return r.stack.groupBridge.idle(bot) && r.stack.groupBridge.observedP2Result(bot, unknownID, "OUTCOME_UNKNOWN")
	}) {
		return passResult(id, name, []Check{{Name: "release-whitelist-restores-approved", Pass: true}, {Name: "release-unknown-receipt"}, {Name: "release-unknown-idle", Pass: r.stack.groupBridge.idle(bot)}, {Name: "release-unknown-ledger-before-retry", Pass: r.p2LedgerCount("repo:squash_merge", "sandbox/release-unknown", "53") == 1}})
	}
	unknownObserved := r.p2ActionExists(bot, unknownID, "used") && r.p2LedgerCount("repo:squash_merge", "sandbox/release-unknown", "53") == 1
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_execute_wait", Repo: "sandbox/release-unknown", PullRequest: "53", HeadSHA: p2FixtureSHA, AuthorizationID: unknownID}); err != nil || !r.p2Await(func() bool {
		return r.stack.groupBridge.idle(bot) && r.stack.groupBridge.observedP2Result(bot, unknownID, "AUTHORIZATION_USED")
	}) {
		return passResult(id, name, []Check{{Name: "release-whitelist-restores-approved", Pass: true}, {Name: "release-unknown-keeps-used", Pass: unknownObserved}, {Name: "release-unknown-replay-rejected"}})
	}
	unknownLedger := r.p2LedgerCount("repo:squash_merge", "sandbox/release-unknown", "53")
	entries, ledgerErr := readRepoLedger(r.stack.iso.RepoLedger)
	return passResult(id, name, []Check{{Name: "release-whitelist-restores-approved", Pass: releasedWithoutLedger}, {Name: "release-ledger-exactly-once", Pass: ledgerErr == nil && r.p2LedgerCount("repo:squash_merge", "sandbox/release", "52") == 1 && len(repoActionLedger(entries)) == before+2}, {Name: "release-unknown-keeps-used", Pass: unknownObserved && unknownLedger == 1}})
}

func (r *runner) scenarioP2ExpiryTimer() ScenarioResult {
	id, name := "0152-P2-ExpiryTimer", "in-process expiry blocks repository execution"
	beforeEntries, err := readRepoLedger(r.stack.iso.RepoLedger)
	if err != nil {
		return passResult(id, name, []Check{{Name: "timer-ledger-baseline"}})
	}
	before := len(repoActionLedger(beforeEntries))
	bot, err := r.newNamedP2Bot("QA-P2-Timer")
	if err != nil {
		return passResult(id, name, []Check{{Name: "timer-bot"}})
	}
	response, err := r.client.call(r.ctx, "puck.group.create", "relay", map[string]any{"name": "P2 isolated timer", "memberIds": []string{bot, r.assistantID}}, r.step)
	group, _ := dataOf(response)["group"].(map[string]any)
	groupID, _ := group["groupId"].(string)
	if err != nil || groupID == "" {
		return passResult(id, name, []Check{{Name: "timer-group"}})
	}
	action := p2Action{Stage: "merge_card_wait", Repo: "sandbox/timer", PullRequest: "49", HeadSHA: p2FixtureSHA}
	cardChecks, ok := r.p2CardSteps("timer-card", bot, groupID, action)
	if !ok {
		return passResult(id, name, cardChecks)
	}
	authorizationID, _ := r.p2LatestAuth(bot)
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "timer-db"}})
	}
	var expiresAtMS int64
	err = db.QueryRow(`SELECT expires_at_ms FROM authorizations WHERE id=? AND assistant_id=? AND status='pending'`, authorizationID, bot).Scan(&expiresAtMS)
	db.Close()
	if err != nil {
		return passResult(id, name, []Check{{Name: "timer-read-deadline"}})
	}
	advance := time.UnixMilli(expiresAtMS).Sub(r.stack.clock.Now()) + time.Millisecond
	if advance <= 0 {
		return passResult(id, name, []Check{{Name: "timer-fixture-deadline"}})
	}
	r.stack.clock.advance(advance)
	if !r.p2Await(func() bool { return r.p2ActionExists(bot, authorizationID, "expired") }) || !r.p2WaitAuthorizationTurn(bot, authorizationID, "expired") {
		return passResult(id, name, []Check{{Name: "timer-expired-wake"}})
	}
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_execute_wait", Repo: "sandbox/timer", PullRequest: "49", HeadSHA: p2FixtureSHA, AuthorizationID: authorizationID}); err != nil || !r.p2Await(func() bool {
		return r.stack.groupBridge.observedP2Result(bot, authorizationID, "AUTHORIZATION_EXPIRED")
	}) {
		return passResult(id, name, []Check{{Name: "timer-rejected-without-ledger"}})
	}
	entries, ledgerErr := readRepoLedger(r.stack.iso.RepoLedger)
	return passResult(id, name, append(cardChecks, Check{Name: "timer-expired-wake", Pass: true}, Check{Name: "timer-rejected-without-ledger", Pass: ledgerErr == nil && r.p2LedgerCount("repo:squash_merge", "sandbox/timer", "49") == 0 && len(repoActionLedger(entries)) == before}))
}

func rowsForP2Restart(path string) string {
	db, err := openStateDB(path)
	if err != nil {
		return ""
	}
	defer db.Close()
	var value string
	_ = db.QueryRow(`SELECT id||'|'||task_key||'|'||dedupe_key||'|'||not_before||'|'||created_at FROM brain_wakes WHERE task_key='authorization:p2-restart-auth:reject'`).Scan(&value)
	return value
}

func (r *runner) p2ExpiryAfterApprovalChecks() []Check {
	beforeEntries, err := readRepoLedger(r.stack.iso.RepoLedger)
	if err != nil {
		return []Check{{Name: "expiry-ledger-baseline"}}
	}
	before := len(repoActionLedger(beforeEntries))
	bot, err := r.newNamedP2Bot("QA-P2-Expiry")
	if err != nil {
		return []Check{{Name: "expiry-bot"}}
	}
	response, err := r.client.call(r.ctx, "puck.group.create", "relay", map[string]any{"name": "P2 isolated expiry", "memberIds": []string{bot, r.assistantID}}, r.step)
	group, _ := dataOf(response)["group"].(map[string]any)
	groupID, _ := group["groupId"].(string)
	if err != nil || groupID == "" {
		return []Check{{Name: "expiry-group"}}
	}
	action := p2Action{Stage: "merge_card_wait", Repo: "sandbox/expiry", PullRequest: "48", HeadSHA: p2FixtureSHA}
	if err := r.p2Send(bot, groupID, "", action); err != nil || !r.p2WaitAuth(bot, "pending", 1) || !r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) }) {
		return []Check{{Name: "expiry-card"}}
	}
	id, _ := r.p2LatestAuth(bot)
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return []Check{{Name: "expiry-db"}}
	}
	db.Close()
	r.stack.stopAgent()
	decisionCommitted := r.p2Decide(bot, id, "approve_once") == nil && r.p2ActionExists(bot, id, "approved")
	db, err = openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return []Check{{Name: "expiry-db"}}
	}
	deadline := r.stack.clock.Now().Add(2 * time.Second)
	_, err = db.Exec(`UPDATE authorizations SET expires_at_ms=?,expires_at=? WHERE id=? AND assistant_id=? AND status='approved'`, deadline.UnixMilli(), deadline.Format(time.RFC3339Nano), id, bot)
	db.Close()
	r.client.Close()
	r.stack.stopRelay()
	if err == nil {
		err = r.stack.startRelay(r.ctx)
	}
	if err == nil {
		r.client, err = dialOwner(r.ctx, r.stack.wsURL(), r.stack.origin, r.stack.pin)
	}
	if !decisionCommitted || err != nil {
		return []Check{{Name: "expiry-approved-wake"}}
	}
	r.stack.clock.advance(deadline.Sub(r.stack.clock.Now()) + time.Millisecond)
	if !r.p2Await(func() bool { return r.p2ActionExists(bot, id, "expired") }) {
		return []Check{{Name: "expiry-persisted"}}
	}
	approvedWakeCount := r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?`, bot, "authorization:"+id+":approve_once")
	expiredWakeRetained := r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?`, bot, "authorization:"+id+":expired") == 1
	if err := r.stack.startAgent(r.ctx); err != nil {
		return []Check{{Name: "expiry-agent-restart"}}
	}
	if err := r.waitDevice(); err != nil {
		return []Check{{Name: "expiry-agent-ready"}}
	}
	expiredTurn := r.p2Await(func() bool {
		return r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?`, bot, "authorization:"+id+":expired") == 0 && r.stack.groupBridge.idle(bot)
	}) && r.p2WaitAuthorizationTurn(bot, id, "expired")
	if err := r.p2Send(bot, groupID, "", p2Action{Stage: "merge_execute_wait", Repo: "sandbox/expiry", PullRequest: "48", HeadSHA: p2FixtureSHA, AuthorizationID: id}); err != nil || !r.p2Await(func() bool {
		return r.stack.groupBridge.observedP2Result(bot, id, "AUTHORIZATION_EXPIRED")
	}) {
		return []Check{{Name: "expiry-rejected-without-ledger"}}
	}
	entries, ledgerErr := readRepoLedger(r.stack.iso.RepoLedger)
	return []Check{{Name: "expiry-approved-wake", Pass: decisionCommitted && approvedWakeCount == 0}, {Name: "expiry-persisted", Pass: expiredWakeRetained && expiredTurn}, {Name: "expiry-rejected-without-ledger", Pass: ledgerErr == nil && r.p2LedgerCount("repo:squash_merge", "sandbox/expiry", "48") == 0 && len(repoActionLedger(entries)) == before}}
}

func (r *runner) p2WaitAuthorizationTurn(bot, authorizationID, decision string) bool {
	return r.p2Await(func() bool {
		for _, observation := range r.stack.snapshotBrainTurns() {
			if observation.assistantID == bot && observation.wakeKey == "authorization:"+authorizationID+":"+decision {
				return true
			}
		}
		return false
	})
}

func (r *runner) scenarioP2Rollback() ScenarioResult {
	id, name := "0152-P2-Rollback", "baseline Relay rejects DB15 without rewriting"
	root := filepath.Join(r.stack.iso.Root, "p2-rollback")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return passResult(id, name, []Check{{Name: "directory"}})
	}
	baseline, err := buildP2RelayAt(root, "e1c4ad3")
	if err != nil {
		return passResult(id, name, []Check{{Name: "baseline-build", Detail: err.Error()}})
	}
	current, err := buildRelayFixture(r.ctx, root, false)
	if err != nil {
		return passResult(id, name, []Check{{Name: "current-build"}})
	}
	dataDir := filepath.Join(root, "puck")
	path := filepath.Join(dataDir, "puck.db")
	token, _ := randomHex(32)
	baselineProcess, err := startRelayProcess(r.ctx, baseline, root, dataDir, token)
	if err != nil {
		return passResult(id, name, []Check{{Name: "baseline-start"}})
	}
	db, err := openStateDB(path)
	if err != nil {
		baselineProcess.stop()
		return passResult(id, name, []Check{{Name: "db14-open"}})
	}
	var version int
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&version)
	backup := filepath.Join(root, "db14-backup.db")
	_, backupErr := db.Exec(`VACUUM INTO ?`, backup)
	db.Close()
	baselineProcess.stop()
	if version != 14 || backupErr != nil {
		return passResult(id, name, []Check{{Name: "db14-online-backup"}})
	}
	upgraded, err := startRelayProcess(r.ctx, current, root, dataDir, token)
	if err != nil {
		return passResult(id, name, []Check{{Name: "upgrade-start"}})
	}
	db, _ = openStateDB(path)
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&version)
	db.Close()
	upgraded.stop()
	before, _ := fileDigest(path)
	rejected, err := startRelayProcess(r.ctx, baseline, root, dataDir, token)
	if err != nil {
		return passResult(id, name, []Check{{Name: "reject-start"}})
	}
	owner, ownerErr := rejected.owner(r.ctx)
	code := ""
	if ownerErr == nil {
		result, callErr := owner.callOnce(r.ctx, "puck.group.list", "relay", map[string]any{}, 20*time.Second)
		if callErr == nil {
			code = outcomeCode(result)
		}
		owner.Close()
	}
	rejected.stop()
	after, _ := fileDigest(path)
	checks := []Check{{Name: "db14-online-backup", Pass: true}, {Name: "db15-created", Pass: version == 15}, {Name: "baseline-rejects-db15-without-rewrite", Pass: code == "PUCK_UNAVAILABLE" && before == after}}
	contents, readErr := os.ReadFile(backup)
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	if readErr == nil {
		readErr = os.WriteFile(path, contents, 0o600)
	}
	restored, restoreErr := startRelayProcess(r.ctx, baseline, root, dataDir, token)
	if restoreErr == nil {
		defer restored.stop()
	}
	restoredVersion, restoredVersionErr := fixtureSchemaVersion(path)
	sent := ""
	if restoreErr == nil && readErr == nil {
		db, dbErr := openStateDB(path)
		if dbErr == nil {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			_, writeErr := db.Exec(`INSERT INTO groups(id,name,created_at) VALUES('p2-rollback-group','fixture',?)`, now)
			for _, bot := range []string{"p2-rollback-first", "p2-rollback-second"} {
				if writeErr != nil {
					break
				}
				_, writeErr = db.Exec(`INSERT INTO assistants(id,name,brain_device_id,brain_cwd,toolset_version,status,created_at,updated_at) VALUES(?,?,?,'fixture',14,'ready',?,?)`, bot, bot, "offline-fixture", now, now)
				if writeErr == nil {
					_, writeErr = db.Exec(`INSERT INTO group_members(group_id,assistant_id,position) VALUES('p2-rollback-group',?,0)`, bot)
				}
			}
			db.Close()
			readErr = writeErr
		} else {
			readErr = dbErr
		}
		owner, ownerErr := restored.owner(r.ctx)
		if ownerErr == nil {
			response, callErr := owner.callOnce(r.ctx, "puck.group.message.send", "relay", map[string]any{"groupId": "p2-rollback-group", "clientMessageId": newID(), "text": "rollback fixture"}, 20*time.Second)
			if callErr == nil {
				sent = outcomeCode(response)
			} else {
				readErr = callErr
			}
			owner.Close()
		} else {
			readErr = ownerErr
		}
	}
	var groupMessages int
	db, dbErr := openStateDB(path)
	if dbErr == nil {
		_ = db.QueryRow(`SELECT COUNT(*) FROM group_messages WHERE group_id='p2-rollback-group' AND role='user'`).Scan(&groupMessages)
		db.Close()
	}
	return passResult(id, name, append(checks, Check{Name: "restore-db14-baseline-read-write", Pass: readErr == nil && restoreErr == nil && restoredVersionErr == nil && restoredVersion == 14 && sent == "accepted" && groupMessages == 1}))
}

func buildP2RelayAt(root, revision string) (string, error) {
	source := filepath.Join(root, "baseline-"+revision)
	if err := os.MkdirAll(source, 0o700); err != nil {
		return "", err
	}
	archive := filepath.Join(root, "baseline-"+revision+".tar")
	command := exec.Command("git", "archive", "--output", archive, revision)
	command.Dir = moduleRoot()
	if err := isolateRepositoryCommand(command, root, "/usr/bin:/bin:/usr/sbin:/sbin", ""); err != nil {
		return "", err
	}
	if err := command.Run(); err != nil {
		return "", err
	}
	if err := exec.Command("tar", "-xf", archive, "-C", source).Run(); err != nil {
		return "", err
	}
	binary := filepath.Join(root, "relay-baseline")
	build := exec.Command("go", "build", "-o", binary, "./cmd/relay")
	build.Dir = source
	if err := build.Run(); err != nil {
		return "", err
	}
	return binary, nil
}

// p2CardSteps runs send -> wait for one pending card -> wait for the brain to
// go idle as separate, timed checks (#109: timer-card used to fold all three
// into one detail-less failure).
func (r *runner) p2CardSteps(prefix, bot, groupID string, action p2Action) ([]Check, bool) {
	started := time.Now()
	sendErr := r.p2Send(bot, groupID, "", action)
	sent := time.Since(started)
	pending, pendingDetail := false, ""
	var pendingFor time.Duration
	if sendErr == nil {
		waitStarted := time.Now()
		pending = r.p2WaitAuth(bot, "pending", 1)
		pendingFor = time.Since(waitStarted)
		authID, status := r.p2LatestAuth(bot)
		pendingDetail = fmt.Sprintf("latestStatus=%s latestSet=%t pendingCount=%d", status, authID != "", r.groupScalar(`SELECT COUNT(*) FROM authorizations WHERE assistant_id=? AND status='pending'`, bot))
	}
	idle, idleDetail := false, ""
	var idleFor time.Duration
	if pending {
		waitStarted := time.Now()
		idle = r.p2Await(func() bool { return r.stack.groupBridge.idle(bot) })
		idleFor = time.Since(waitStarted)
		idleDetail = "busyTurnSet=" + fmt.Sprint(r.stack.groupBridge.busyTurn(bot) != "")
	}
	return p2CardChecks(prefix, sendErr, sent, pending, pendingFor, pendingDetail, idle, idleFor, idleDetail)
}

func p2CardChecks(prefix string, sendErr error, sent time.Duration, pending bool, pendingFor time.Duration, pendingDetail string, idle bool, idleFor time.Duration, idleDetail string) ([]Check, bool) {
	send := Check{Name: prefix + "-send", Pass: sendErr == nil, Detail: fmt.Sprintf("ms=%d", sent.Milliseconds())}
	if sendErr != nil {
		send.Detail += " error=" + sendErr.Error()
		return []Check{send, {Name: prefix + "-pending", Detail: "not-run"}, {Name: prefix + "-idle", Detail: "not-run"}}, false
	}
	pendingCheck := Check{Name: prefix + "-pending", Pass: pending, Detail: fmt.Sprintf("ms=%d %s", pendingFor.Milliseconds(), pendingDetail)}
	if !pending {
		return []Check{send, pendingCheck, {Name: prefix + "-idle", Detail: "not-run"}}, false
	}
	idleCheck := Check{Name: prefix + "-idle", Pass: idle, Detail: fmt.Sprintf("ms=%d %s", idleFor.Milliseconds(), idleDetail)}
	return []Check{send, pendingCheck, idleCheck}, idle
}
