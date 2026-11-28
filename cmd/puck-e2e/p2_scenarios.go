package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/wu8685/Ariel/internal/puck/toolcontract"
)

const p2FixtureSHA = "0123456789abcdef0123456789abcdef01234567"

type p2Action struct {
	Stage, GroupID, ChainKey, Repo, Tag, Target, CWD string
	PullRequest, HeadSHA                             string
	AuthorizationID                                  string
}

func (r *runner) p2Instruction(action p2Action) string {
	body, _ := json.Marshal(action)
	return "这是隔离仓库动作验收。严格按给定阶段调用工具，不运行其它命令。0152_P2_ACTION " + string(body)
}

func (r *runner) p2Send(bot, group, chain string, action p2Action) error {
	action.GroupID, action.ChainKey = group, chain
	if action.CWD == "" {
		action.CWD = r.stack.iso.WorkspaceA
	}
	return r.groupSend(relayFixture{group: group}, newID(), "@"+bot+"\n"+r.p2Instruction(action))
}

func (r *runner) p2WaitAuth(bot, status string, count int) bool {
	return r.awaitGroup(func() bool {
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
	return r.awaitGroup(func() bool {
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

func (r *runner) p2Wake(authID string) map[string]any {
	return map[string]any{"Stage": "authorization_wake", "AuthorizationID": authID}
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
	response, err := r.client.call(r.ctx, "puck.authorization.decide", "relay", map[string]any{"assistantId": bot, "authorizationId": id, "decision": decision}, r.step)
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
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "db"}})
	}
	var assistant string
	err = db.QueryRow(`SELECT assistant_id FROM authorizations WHERE status='used' AND (b7=1 OR action_type LIKE 'repo:%') ORDER BY rowid DESC LIMIT 1`).Scan(&assistant)
	entries, ledgerErr := readRepoLedger(r.stack.iso.RepoLedger)
	actions := repoActionLedger(entries)
	matched := 0
	for _, entry := range actions {
		var count int
		if len(entry.Argv) >= 3 && entry.Argv[0] == "gh" && entry.Argv[1] == "pr" && entry.Argv[2] == "merge" {
			_ = db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE assistant_id=? AND status='used' AND (b7=1 OR action_type='repo:squash_merge')`, assistant).Scan(&count)
		} else {
			_ = db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE assistant_id=? AND status='used' AND (b7=1 OR action_type='repo:create_tag')`, assistant).Scan(&count)
		}
		if count > 0 {
			matched++
		}
	}
	db.Close()
	checks := []Check{{Name: "ledger-entries", Pass: ledgerErr == nil && len(actions) > 0}, {Name: "every-mutation-has-used-auth", Pass: matched == len(actions)}}
	return passResult(id, name, checks)
}

func (r *runner) scenarioP2LaurenFlow() ScenarioResult {
	id, name := "0152-P2-LaurenFlow", "isolated repository authorization flow"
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
	merge := func(pr string, stage string) error {
		return r.p2Send(qa, groupID, "p2-lauren", p2Action{Stage: stage, Repo: "sandbox/lauren", PullRequest: pr, HeadSHA: p2FixtureSHA})
	}
	if err := merge("27", "merge_card"); err != nil || !r.p2WaitAuth(qa, "pending", 1) {
		return passResult(id, name, append(checks, Check{Name: "first-merge-card"}))
	}
	authID, _ := r.p2LatestAuth(qa)
	checks = append(checks, Check{Name: "full-merge-card", Pass: authID != ""})
	if err := r.p2Decide(qa, authID, "approve_always"); err != nil || !r.awaitGroup(func() bool {
		return r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=?`, qa, "authorization:"+authID+":approve_always") == 0
	}) {
		return passResult(id, name, append(checks, Check{Name: "approve-always-wake"}))
	}
	if err := merge("27", "merge_execute"); err != nil || !r.awaitGroup(func() bool { _, status := r.p2LatestAuth(qa); return status == "used" }) {
		return passResult(id, name, append(checks, Check{Name: "first-merge-execute"}))
	}
	checks = append(checks, Check{Name: "merge-used", Pass: true})
	if err := r.p2Send(qa, groupID, "p2-lauren", p2Action{Stage: "tag_card", Repo: "sandbox/lauren", Tag: "v0.3.0", Target: p2FixtureSHA}); err != nil || !r.p2WaitAuth(qa, "pending", 1) {
		return passResult(id, name, append(checks, Check{Name: "tag-card"}))
	}
	tagID, _ := r.p2LatestAuth(qa)
	checks = append(checks, Check{Name: "tag-still-card-after-merge-rule", Pass: tagID != authID})
	if err := r.p2Decide(qa, tagID, "approve_once"); err != nil {
		return passResult(id, name, append(checks, Check{Name: "tag-approval"}))
	}
	if err := r.p2Send(qa, groupID, "p2-lauren", p2Action{Stage: "tag_execute", Repo: "sandbox/lauren", Tag: "v0.3.0", Target: p2FixtureSHA}); err != nil || !r.p2WaitAuth(qa, "used", 2) {
		return passResult(id, name, append(checks, Check{Name: "tag-execute"}))
	}
	if err := merge("28", "merge_rule"); err != nil || !r.p2WaitAuth(qa, "used", 3) {
		return passResult(id, name, append(checks, Check{Name: "second-merge-rule"}))
	}
	checks = append(checks, Check{Name: "merge-rule-auto-record", Pass: r.groupScalar(`SELECT COUNT(*) FROM conversation_messages WHERE assistant_id=? AND kind='notice'`, qa) >= 1})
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
	checks = append(checks, Check{Name: "revocation-restores-card", Pass: true})
	checks = append(checks, r.p2StoppedChainChecks(qa, groupID)...)
	return passResult(id, name, checks)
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
	before := r.groupScalar(`SELECT COUNT(*) FROM group_relay_chains WHERE group_id=?`, group)
	hops := r.groupScalar(`SELECT COALESCE(SUM(hop_count),0) FROM group_relay_chains WHERE group_id=?`, group)
	id, _ := r.p2LatestAuth(bot)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return []Check{{Name: "stopped-chain-fixture"}}
	}
	_, err = db.Exec(`UPDATE group_relay_chains SET status='stopped' WHERE group_id=? AND chain_key='p2-lauren'`, group)
	if err == nil {
		_, err = db.Exec(`INSERT INTO authorizations(id,assistant_id,action_json,action_hash,source_message_id,rules_hit,status,expires_at,created_at,kind,issued_by,decision,action_type,repo,group_id,chain_key,group_message_id,expires_at_ms) VALUES(?,?,?,?,'','[]','approved',?,?, 'decision','card','approve_once','repo:squash_merge','sandbox/lauren',?,?,?,?)`, "p2-stopped-auth", bot, `{"tool":"request_authorization"}`, "p2-stopped-hash", now, now, group, "p2-lauren", "p2-stopped-message", time.Now().Add(time.Hour).UnixMilli())
	}
	if err == nil {
		_, err = db.Exec(`INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at) VALUES(?,?,?,?,'approve_once','',?,?)`, "p2-stopped-wake", bot, "authorization:p2-stopped-auth:approve_once", "authorization:p2-stopped-auth:approve_once", now, now)
	}
	db.Close()
	delivered := err == nil && r.awaitGroup(func() bool { return r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE id='p2-stopped-wake'`) == 0 })
	afterMessages := r.groupScalar(`SELECT COUNT(*) FROM group_messages WHERE group_id=?`, group)
	afterHops := r.groupScalar(`SELECT COALESCE(SUM(hop_count),0) FROM group_relay_chains WHERE group_id=?`, group)
	return []Check{{Name: "stopped-chain-wake-delivered", Pass: delivered && id != ""}, {Name: "stopped-chain-message-without-hop-or-chain", Pass: afterMessages > 0 && afterHops == hops && r.groupScalar(`SELECT COUNT(*) FROM group_relay_chains WHERE group_id=?`, group) == before}}
}

func (r *runner) scenarioP2WakeRestart() ScenarioResult {
	id, name := "0152-P2-WakeRestart", "authorization wake survives Relay restart"
	bot, err := r.newNamedP2Bot("QA-P2-Restart")
	if err != nil {
		return passResult(id, name, []Check{{Name: "bot"}})
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, []Check{{Name: "db"}})
	}
	_, err = db.Exec(`INSERT INTO authorizations(id,assistant_id,action_json,action_hash,source_message_id,rules_hit,status,expires_at,created_at,kind,issued_by,decision,action_type,repo,pull_request,head_sha,expires_at_ms) VALUES(?,?,?,?,'','[]','approved',?,?,'decision','card','approve_once','repo:squash_merge','sandbox/lauren',27,?,?)`, "p2-restart-auth", bot, `{"tool":"request_authorization"}`, "p2-restart-hash", now, now, p2FixtureSHA, time.Now().Add(time.Hour).UnixMilli())
	if err == nil {
		_, err = db.Exec(`INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at) VALUES(?,?,?,?,'approve_once','',?,?)`, "p2-restart-wake", bot, "authorization:p2-restart-auth:approve_once", "authorization:p2-restart-auth:approve_once", now, now)
	}
	db.Close()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture"}})
	}
	r.client.Close()
	if err := r.stack.restart(r.ctx); err != nil || r.stack.startAgent(r.ctx) != nil {
		return passResult(id, name, []Check{{Name: "restart"}})
	}
	r.client, err = dialOwner(r.ctx, r.stack.wsURL(), r.stack.origin, r.stack.pin)
	if err != nil || r.waitDevice() != nil {
		return passResult(id, name, []Check{{Name: "owner-reconnect"}})
	}
	delivered := r.awaitGroup(func() bool { return r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE id='p2-restart-wake'`) == 0 })
	time.Sleep(500 * time.Millisecond)
	return passResult(id, name, []Check{{Name: "restart-wake-exactly-once", Pass: delivered && r.groupScalar(`SELECT COUNT(*) FROM brain_wakes WHERE task_key='authorization:p2-restart-auth:approve_once'`) == 0}})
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
	return passResult(id, name, append(checks, Check{Name: "restore-db14-baseline-start", Pass: readErr == nil && restoreErr == nil}))
}

func buildP2RelayAt(root, revision string) (string, error) {
	source := filepath.Join(root, "baseline-"+revision)
	if err := os.MkdirAll(source, 0o700); err != nil {
		return "", err
	}
	archive := filepath.Join(root, "baseline-"+revision+".tar")
	command := exec.Command("git", "archive", "--output", archive, revision)
	command.Dir = moduleRoot()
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

var _ = sql.ErrNoRows
var _ = toolcontract.Version
