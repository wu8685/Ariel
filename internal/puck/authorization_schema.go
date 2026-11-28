package puck

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

var migrationFaultAfterStep int

func migrationFault(step int) error {
	if migrationFaultAfterStep == step {
		return errors.New("injected schema migration failure")
	}
	return nil
}

func migrateAuthorizations15(ctx context.Context, tx *sql.Tx, oldVersion int) error {
	step := 0
	exec := func(statement string, arguments ...any) error {
		if _, err := tx.ExecContext(ctx, statement, arguments...); err != nil {
			return err
		}
		step++
		return migrationFault(step)
	}
	if oldVersion < 15 {
		upgradedAt := time.Now()
		var authorizationsTable int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='authorizations'`).Scan(&authorizationsTable); err != nil {
			return err
		}
		if authorizationsTable == 0 {
			if err := exec(`CREATE TABLE authorizations (
            id TEXT PRIMARY KEY, assistant_id TEXT NOT NULL REFERENCES assistants(id), action_json TEXT NOT NULL, action_hash TEXT NOT NULL,
			source_message_id TEXT NOT NULL DEFAULT '', rules_hit TEXT NOT NULL, status TEXT NOT NULL, expires_at TEXT NOT NULL, decided_at TEXT, created_at TEXT NOT NULL)`); err != nil {
				return err
			}
			if err := exec(`CREATE INDEX IF NOT EXISTS authorizations_assistant ON authorizations(assistant_id, status)`); err != nil {
				return err
			}
		}
		for _, column := range []struct{ name, definition string }{{"action_json", "TEXT NOT NULL DEFAULT ''"}, {"action_hash", "TEXT NOT NULL DEFAULT ''"}, {"rules_hit", "TEXT NOT NULL DEFAULT '[]'"}, {"expires_at", "TEXT NOT NULL DEFAULT ''"}, {"decided_at", "TEXT"}, {"created_at", "TEXT NOT NULL DEFAULT ''"}} {
			var present int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('authorizations') WHERE name=?`, column.name).Scan(&present); err != nil {
				return err
			}
			if present == 0 {
				if err := exec(`ALTER TABLE authorizations ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
					return err
				}
			}
		}
		var wakesTable int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='brain_wakes'`).Scan(&wakesTable); err != nil {
			return err
		}
		if wakesTable == 0 {
			if err := exec(`CREATE TABLE brain_wakes (
            id TEXT PRIMARY KEY, assistant_id TEXT NOT NULL, task_key TEXT NOT NULL, dedupe_key TEXT NOT NULL,
            status TEXT NOT NULL, summary TEXT NOT NULL, watch_only INTEGER NOT NULL DEFAULT 0,
            not_before TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(assistant_id, task_key))`); err != nil {
				return err
			}
		}
		var rulesTable int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='authorization_rules'`).Scan(&rulesTable); err != nil {
			return err
		}
		if rulesTable == 0 {
			if err := exec(`CREATE TABLE authorization_rules (
            id TEXT PRIMARY KEY, assistant_id TEXT NOT NULL REFERENCES assistants(id), action_type TEXT NOT NULL, device_id TEXT NOT NULL,
            cwd_root TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(assistant_id,action_type,device_id,cwd_root))`); err != nil {
				return err
			}
		}
		for _, column := range []struct{ name, definition string }{
			{"kind", "TEXT NOT NULL DEFAULT 'execution'"}, {"issued_by", "TEXT NOT NULL DEFAULT 'card'"},
			{"rule_id", "TEXT NOT NULL DEFAULT ''"}, {"decision", "TEXT NOT NULL DEFAULT ''"},
			{"action_type", "TEXT NOT NULL DEFAULT ''"}, {"repo", "TEXT NOT NULL DEFAULT ''"},
			{"tag", "TEXT NOT NULL DEFAULT ''"}, {"head_sha", "TEXT NOT NULL DEFAULT ''"},
			{"target", "TEXT NOT NULL DEFAULT ''"}, {"pull_request", "INTEGER NOT NULL DEFAULT 0"},
			{"b7", "INTEGER NOT NULL DEFAULT 0"}, {"group_id", "TEXT NOT NULL DEFAULT ''"},
			{"chain_key", "TEXT NOT NULL DEFAULT ''"}, {"group_message_id", "TEXT NOT NULL DEFAULT ''"},
			{"expires_at_ms", "INTEGER NOT NULL DEFAULT 0"}, {"approved_at", "TEXT"},
			{"used_at", "TEXT"}, {"used_at_ms", "INTEGER"},
			{"claim_token", "TEXT NOT NULL DEFAULT ''"}, {"claimed_tool", "TEXT NOT NULL DEFAULT ''"},
		} {
			var present int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('authorizations') WHERE name=?`, column.name).Scan(&present); err != nil {
				return err
			}
			if present == 0 {
				if err := exec(`ALTER TABLE authorizations ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
					return err
				}
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,action_json,status,expires_at FROM authorizations`)
		if err != nil {
			return err
		}
		type oldAuthorization struct{ id, action, status, expires string }
		var old []oldAuthorization
		for rows.Next() {
			var row oldAuthorization
			if err := rows.Scan(&row.id, &row.action, &row.status, &row.expires); err != nil {
				rows.Close()
				return err
			}
			old = append(old, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, row := range old {
			var action FrozenAction
			_ = json.Unmarshal([]byte(row.action), &action)
			kind := "execution"
			if action.Tool == "request_authorization" {
				kind = "decision"
			}
			expires := int64(0)
			if parsed, err := time.Parse(time.RFC3339Nano, row.expires); err == nil {
				expires = parsed.UnixMilli()
			}
			if _, err := tx.ExecContext(ctx, `UPDATE authorizations SET kind=?,action_type=?,expires_at_ms=? WHERE id=?`, kind, action.ActionType, expires, row.id); err != nil {
				return err
			}
		}
		step++
		if err := migrationFault(step); err != nil {
			return err
		}
		if err := exec(`UPDATE authorizations SET status='used',used_at=decided_at,used_at_ms=CAST(strftime('%s',decided_at) AS INTEGER)*1000 WHERE status='consumed'`); err != nil {
			return err
		}
		if err := exec(`UPDATE authorizations SET status='expired',decision='expired',decided_at=?,expires_at_ms=? WHERE status IN ('pending','approved')`, nowText(upgradedAt), upgradedAt.UnixMilli()); err != nil {
			return err
		}
		rows, err = tx.QueryContext(ctx, `SELECT id,assistant_id FROM authorizations WHERE kind='decision' AND status='expired' AND decision='expired'`)
		if err != nil {
			return err
		}
		var decisions []struct{ id, assistant string }
		for rows.Next() {
			var row struct{ id, assistant string }
			if err := rows.Scan(&row.id, &row.assistant); err != nil {
				rows.Close()
				return err
			}
			decisions = append(decisions, row)
		}
		rows.Close()
		for _, row := range decisions {
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_messages SET card_json=json_set(card_json,'$.cardState','expired','$.decision','expired') WHERE id=?`, "authorization-card:"+row.id); err != nil {
				return err
			}
			var active int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM assistants WHERE id=? AND deleted_at IS NULL`, row.assistant).Scan(&active); err != nil {
				return err
			}
			if active == 0 {
				continue
			}
			key := "authorization:" + row.id + ":expired"
			if _, err := tx.ExecContext(ctx, `INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at) VALUES(?,?,?,?,?,'schema_upgrade',?,?) ON CONFLICT(assistant_id,task_key) DO NOTHING`, randomID("wake"), row.assistant, key, key, "expired", nowText(upgradedAt), nowText(upgradedAt)); err != nil {
				return err
			}
		}
		var executionCards []string
		executionRows, err := tx.QueryContext(ctx, `SELECT id FROM authorizations WHERE kind='execution' AND status='expired' AND decision='expired'`)
		if err != nil {
			return err
		}
		for executionRows.Next() {
			var id string
			if err := executionRows.Scan(&id); err != nil {
				executionRows.Close()
				return err
			}
			executionCards = append(executionCards, id)
		}
		if err := executionRows.Close(); err != nil {
			return err
		}
		for _, id := range executionCards {
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_messages SET card_json=json_set(card_json,'$.cardState','expired','$.decision','expired') WHERE id=?`, "authorization-card:"+id); err != nil {
				return err
			}
		}
		if err := exec(`DROP INDEX IF EXISTS authorizations_pending_source_message`); err != nil {
			return err
		}
		if err := exec(`CREATE UNIQUE INDEX IF NOT EXISTS authorizations_pending_source_action ON authorizations(assistant_id,source_message_id,action_hash) WHERE source_message_id<>'' AND status='pending'`); err != nil {
			return err
		}
		if err := exec(`CREATE INDEX IF NOT EXISTS authorizations_expiry ON authorizations(status,expires_at_ms)`); err != nil {
			return err
		}
		if err := exec(`CREATE INDEX IF NOT EXISTS authorizations_rule ON authorizations(rule_id) WHERE rule_id<>''`); err != nil {
			return err
		}
		if err := exec(`DROP TABLE IF EXISTS authorization_rules_v15`); err != nil {
			return err
		}
		if err := exec(`CREATE TABLE authorization_rules_v15 (
  id TEXT PRIMARY KEY,
  assistant_id TEXT NOT NULL REFERENCES assistants(id),
  action_type TEXT NOT NULL,
  device_id TEXT NOT NULL,
  cwd_root TEXT NOT NULL,
  repo TEXT NOT NULL DEFAULT '',
  host TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  CHECK ((action_type LIKE 'repo:%' AND repo <> '' AND device_id = '' AND cwd_root = '')
      OR (action_type NOT LIKE 'repo:%' AND repo = '')),
  UNIQUE(assistant_id, action_type, device_id, cwd_root, repo))`); err != nil {
			return err
		}
		if err := exec(`INSERT INTO authorization_rules_v15(id,assistant_id,action_type,device_id,cwd_root,repo,host,created_at) SELECT id,assistant_id,action_type,device_id,cwd_root,'','',created_at FROM authorization_rules`); err != nil {
			return err
		}
		if err := exec(`DROP TABLE authorization_rules`); err != nil {
			return err
		}
		if err := exec(`ALTER TABLE authorization_rules_v15 RENAME TO authorization_rules`); err != nil {
			return err
		}
		if err := exec(`DROP INDEX IF EXISTS authorization_rules_assistant`); err != nil {
			return err
		}
		if err := exec(`CREATE INDEX authorization_rules_assistant ON authorization_rules(assistant_id, created_at)`); err != nil {
			return err
		}
		step++
		if err := migrationFault(step); err != nil {
			return err
		}
	}
	return nil
}
