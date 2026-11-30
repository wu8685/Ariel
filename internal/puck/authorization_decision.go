package puck

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var decisionFaultAfterStep int

func decisionFault(step int) error {
	if decisionFaultAfterStep == step {
		return errors.New("injected authorization decision failure")
	}
	return nil
}

func (m *Module) decideStoredAuthorization(ctx context.Context, auth Authorization, decision, host string) error {
	if decision != "approve_once" && decision != "approve_always" && decision != "reject" {
		return errors.New("invalid authorization decision")
	}
	var action FrozenAction
	if json.Unmarshal([]byte(auth.ActionJSON), &action) != nil {
		return errors.New("invalid frozen authorization")
	}
	if HashAction(action) != auth.ActionHash {
		return ErrActionChanged
	}
	if decision != "reject" && auth.RejectOnly {
		return ErrAuthorizationScopeInvalid
	}
	if decision == "approve_always" && (auth.B7 || !validAuthorizationScope(action) || auth.Kind == "decision" && strings.HasPrefix(action.ActionType, "repo:") && auth.Repo == "" || !strings.HasPrefix(action.ActionType, "repo:") && !m.knownDevice(action.DeviceID)) {
		return ErrAuthorizationScopeInvalid
	}
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hash string
	if err := tx.QueryRowContext(ctx, `SELECT action_hash FROM authorizations WHERE id=? AND assistant_id=?`, auth.ID, auth.AssistantID).Scan(&hash); err != nil {
		return err
	}
	if hash != auth.ActionHash {
		return ErrActionChanged
	}
	if err := decisionFault(1); err != nil {
		return err
	}
	now := m.now()
	status := "approved"
	if decision == "reject" {
		status = "rejected"
	}
	if auth.Kind == "execution" && status == "approved" {
		status = "used"
	}
	result, err := tx.ExecContext(ctx, `UPDATE authorizations SET status=?,decision=?,decided_at=?,approved_at=CASE WHEN ?='approved' THEN ? ELSE approved_at END,used_at=CASE WHEN ?='used' THEN ? ELSE used_at END,used_at_ms=CASE WHEN ?='used' THEN ? ELSE used_at_ms END,expires_at_ms=CASE WHEN ?='approved' THEN ? ELSE expires_at_ms END WHERE assistant_id=? AND id=? AND status='pending' AND action_hash=? AND expires_at_ms>?`, status, decision, nowText(now), status, nowText(now), status, nowText(now), status, now.UnixMilli(), status, now.Add(authorizationUseTTL).UnixMilli(), auth.AssistantID, auth.ID, auth.ActionHash, now.UnixMilli())
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		var currentStatus string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM authorizations WHERE id=? AND assistant_id=?`, auth.ID, auth.AssistantID).Scan(&currentStatus); err != nil {
			return err
		}
		if currentStatus == "expired" {
			return ErrAuthorizationExpired
		}
		if err := expireAuthorizationTx(ctx, tx, m.store, auth, now, ""); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		m.store.markChanged()
		return ErrAuthorizationExpired
	}
	if err := decisionFault(2); err != nil {
		return err
	}
	if decision == "approve_always" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO authorization_rules(id,assistant_id,action_type,device_id,cwd_root,repo,host,created_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(assistant_id,action_type,device_id,cwd_root,repo) DO NOTHING`, randomID("rule"), auth.AssistantID, action.ActionType, action.DeviceID, action.CWD, action.Repo, host, nowText(now)); err != nil {
			return err
		}
	}
	if err := decisionFault(3); err != nil {
		return err
	}
	if auth.Kind == "decision" {
		key := "authorization:" + auth.ID + ":" + decision
		if _, err := tx.ExecContext(ctx, `INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(assistant_id,task_key) DO NOTHING`, newUUID(), auth.AssistantID, key, key, decision, "", nowText(now), nowText(now)); err != nil {
			return err
		}
	}
	if err := decisionFault(4); err != nil {
		return err
	}
	state := decision
	if status == "approved" {
		state = "approved"
	}
	if auth.Kind == "execution" && status == "used" {
		state = "used"
	}
	if status == "rejected" {
		state = "rejected"
	}
	if err := finalizeCardTx(ctx, tx, auth.AssistantID, "authorization-card:"+auth.ID, state, map[string]any{"decision": decision, "decidedAt": now}); err != nil {
		return err
	}
	if err := decisionFault(5); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.store.markChanged()
	m.rearmAuthorizationExpiry()
	return nil
}

func (s *Store) recoverUnfinishedExecutionAuthorizations(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE conversation_messages
		SET card_json=json_set(card_json,'$.notice','已批准，未执行','$.executionOutcome','interrupted')
		WHERE kind='authorization' AND CASE WHEN json_valid(card_json)
		THEN json_extract(card_json,'$.cardState')='used' AND json_extract(card_json,'$.executionOutcome') IS NULL ELSE FALSE END
		AND id IN (SELECT 'authorization-card:'||id FROM authorizations WHERE kind='execution' AND status='used')`)
	return err
}

func finalizeCardTx(ctx context.Context, tx *sql.Tx, assistantID, messageID, state string, extra map[string]any) error {
	var raw string
	if err := tx.QueryRowContext(ctx, `SELECT card_json FROM conversation_messages WHERE assistant_id=? AND id=?`, assistantID, messageID).Scan(&raw); err != nil {
		return err
	}
	var card map[string]any
	if json.Unmarshal([]byte(raw), &card) != nil {
		card = map[string]any{}
	}
	card["cardState"] = state
	for key, value := range extra {
		card[key] = value
	}
	encoded, _ := json.Marshal(card)
	_, err := tx.ExecContext(ctx, `UPDATE conversation_messages SET card_json=? WHERE assistant_id=? AND id=?`, string(encoded), assistantID, messageID)
	return err
}

func expireAuthorizationTx(ctx context.Context, tx *sql.Tx, store *Store, auth Authorization, now time.Time, reason string) error {
	if reason == "" {
		reason = "pending_expired"
		if auth.Status == "approved" {
			reason = "approved_unused_expired"
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE authorizations SET status='expired',decision='expired',decided_at=? WHERE id=? AND status IN ('pending','approved') AND expires_at_ms<=?`, nowText(now), auth.ID, now.UnixMilli())
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM authorizations WHERE id=?`, auth.ID).Scan(&status); err != nil {
			return err
		}
		if status != "pending" && status != "approved" {
			return ErrAuthorizationConsumed
		}
		return nil
	}
	if auth.Kind == "decision" && auth.IssuedBy == "card" {
		key := "authorization:" + auth.ID + ":expired"
		if _, err := tx.ExecContext(ctx, `INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at) VALUES(?,?,?,?,'expired',?,?,?) ON CONFLICT(assistant_id,task_key) DO NOTHING`, newUUID(), auth.AssistantID, key, key, reason, nowText(now), nowText(now)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM brain_wakes WHERE assistant_id=? AND task_key IN (?,?)`, auth.AssistantID, "authorization:"+auth.ID+":approve_once", "authorization:"+auth.ID+":approve_always"); err != nil {
			return err
		}
	}
	if err := finalizeCardTx(ctx, tx, auth.AssistantID, "authorization-card:"+auth.ID, "expired", map[string]any{"decision": "expired"}); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

func authorizationEnvelope(assistant Assistant, auth Authorization) string {
	card := map[string]any{"source": "authorization", "authorizationId": auth.ID, "decision": auth.Decision, "actionType": auth.ActionType, "repo": auth.Repo, "pullRequest": auth.PullRequest, "tag": auth.Tag, "headSha": auth.HeadSHA, "target": auth.Target, "groupId": auth.GroupID, "chainKey": auth.ChainKey, "groupMessageId": auth.GroupMessageID}
	encoded, _ := json.Marshal(card)
	instruction := "授权 " + auth.ID + "（" + authorizationActionSummary(auth) + "）已拒绝或已过期，不得执行，并向 Walk 说明。"
	if assistant.ToolsetVersion < 15 {
		instruction = "授权结果已返回。当前大脑还是工具集 14，请等待 Desktop Agent 升级到工具集 15 后再执行；直接执行合并或打 tag 仍会经过执行层卡片。"
	} else if auth.Decision == "approve_once" || auth.Decision == "approve_always" {
		instruction = "Walk 已批准 " + authorizationActionSummary(auth) + "。本回合立即执行一次：如果可信上下文里有同设备、同目录的可复用线程就调用 send_turn，否则调用 start_task，并把 repoAuthorization 设为 " + auth.ID + "；" + authorizationCommandHint(auth) + "不要再调用 request_authorization，也不要只回复确认。执行完后在原群聊或原会话里汇报结果。"
	}
	return "PUCK_ENVELOPE assistant=" + assistant.ID + " nonce=" + newUUID() + " kind=authorization\n" + string(encoded) + "\n" + instruction + "\n" + envelopeContext(assistant)
}

func (m *Module) rearmAuthorizationExpiry() {
	m.rearmAuthorizationExpiryLocked()
}

func (m *Module) rearmAuthorizationExpiryLocked() {
	m.authorizationMu.Lock()
	defer m.authorizationMu.Unlock()
	m.authorizationGeneration++
	if m.authorizationTimer != nil {
		m.authorizationTimer.Stop()
		m.authorizationTimer = nil
	}
	var next sql.NullInt64
	if err := m.store.db.QueryRow(`SELECT MIN(expires_at_ms) FROM authorizations WHERE status IN ('pending','approved') AND expires_at_ms>0`).Scan(&next); err != nil || !next.Valid {
		return
	}
	at := time.UnixMilli(next.Int64)
	generation := m.authorizationGeneration
	m.authorizationTimer = m.wakeClock.AfterFunc(max(time.Duration(0), at.Sub(m.now())), func() {
		select {
		case m.authorizationAlarm <- generation:
		case <-m.rootCtx.Done():
		}
	})
}

func (m *Module) expireDueAuthorizations(ctx context.Context) error {
	for {
		rows, err := m.store.db.QueryContext(ctx, `SELECT id,assistant_id FROM authorizations WHERE status IN ('pending','approved') AND expires_at_ms<=? ORDER BY expires_at_ms LIMIT 100`, m.now().UnixMilli())
		if err != nil {
			return err
		}
		var ids [][2]string
		for rows.Next() {
			var id, assistant string
			if err := rows.Scan(&id, &assistant); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, [2]string{id, assistant})
		}
		rows.Close()
		if len(ids) == 0 {
			return nil
		}
		progress := false
		for _, item := range ids {
			auth, err := m.store.Authorization(ctx, item[1], item[0])
			if err != nil || auth.ExpiresAtMS > m.now().UnixMilli() {
				continue
			}
			tx, err := m.store.db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			err = expireAuthorizationTx(ctx, tx, m.store, auth, m.now(), "")
			if err == nil {
				err = tx.Commit()
			} else {
				tx.Rollback()
			}
			if errors.Is(err, ErrAuthorizationConsumed) {
				continue
			}
			if err != nil {
				return err
			}
			m.store.markChanged()
			progress = true
		}
		if !progress {
			return nil
		}
	}
}

func (m *Module) expireAuthorizationNow(ctx context.Context, auth Authorization, reason string) error {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := expireAuthorizationTx(ctx, tx, m.store, auth, m.now(), reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.store.markChanged()
	m.rearmAuthorizationExpiry()
	return nil
}

func authorizationActionSummary(auth Authorization) string {
	switch auth.ActionType {
	case "repo:squash_merge":
		return fmt.Sprintf("%s %s #%d（headSha %s）", auth.ActionType, auth.Repo, auth.PullRequest, auth.HeadSHA)
	case "repo:create_tag":
		return fmt.Sprintf("%s %s tag %s（target %s）", auth.ActionType, auth.Repo, auth.Tag, auth.Target)
	}
	return auth.ActionType
}

func authorizationCommandHint(auth Authorization) string {
	switch auth.ActionType {
	case "repo:squash_merge":
		return fmt.Sprintf("命令必须带 -R、--squash、--match-head-commit，例如 gh pr merge %d -R %s --squash --match-head-commit %s。", auth.PullRequest, auth.Repo, auth.HeadSHA)
	case "repo:create_tag":
		return fmt.Sprintf("命令必须带 -R 和 --target，例如 gh release create %s -R %s --target %s。", auth.Tag, auth.Repo, auth.Target)
	}
	return ""
}
