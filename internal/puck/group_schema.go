package puck

import (
	"context"
	"database/sql"
)

func migrateGroupRelay(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS bot_inbox(assistant_id TEXT NOT NULL,message_id TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(assistant_id,message_id))`,
		`CREATE TABLE IF NOT EXISTS groups(id TEXT PRIMARY KEY,name TEXT NOT NULL,created_at TEXT NOT NULL,deleted_at TEXT)`,
		`CREATE TABLE IF NOT EXISTS group_messages(id TEXT PRIMARY KEY,group_id TEXT NOT NULL REFERENCES groups(id),role TEXT NOT NULL,author_assistant_id TEXT NOT NULL DEFAULT '',kind TEXT NOT NULL,text TEXT NOT NULL DEFAULT '',created_at TEXT NOT NULL)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	var hasSource int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('bot_inbox') WHERE name='source'`).Scan(&hasSource); err != nil {
		return err
	}
	if hasSource == 0 {
		for _, statement := range []string{
			`CREATE TABLE bot_inbox_v14 (
				assistant_id TEXT NOT NULL, source TEXT NOT NULL CHECK(source IN ('conversation','group')),
				message_id TEXT NOT NULL, group_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
				CHECK(source<>'group' OR group_id<>''), PRIMARY KEY(assistant_id,source,message_id))`,
			`INSERT INTO bot_inbox_v14 SELECT assistant_id,'conversation',message_id,'',created_at FROM bot_inbox`,
			`DROP TABLE bot_inbox`,
			`ALTER TABLE bot_inbox_v14 RENAME TO bot_inbox`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
	}
	for _, column := range []struct{ name, definition string }{
		{"owner_assistant_id", "TEXT NOT NULL DEFAULT ''"},
		{"unmentioned_policy", "TEXT NOT NULL DEFAULT 'none' CHECK(unmentioned_policy IN ('none','owner'))"},
		{"relay_enabled", "INTEGER NOT NULL DEFAULT 1 CHECK(relay_enabled IN (0,1))"},
		{"hop_cap", "INTEGER NOT NULL DEFAULT 6 CHECK(hop_cap BETWEEN 2 AND 20)"},
	} {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('groups') WHERE name=?`, column.name).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE groups ADD COLUMN `+column.name+` `+column.definition); err != nil {
				return err
			}
		}
	}
	var taskColumns, taskSource, taskKeys int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(name='source'),0),COALESCE(sum(name IN ('assistant_id','source_message_id')),0) FROM pragma_table_info('tasks')`).Scan(&taskColumns, &taskSource, &taskKeys); err != nil {
		return err
	}
	if taskColumns > 0 && taskSource == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE tasks ADD COLUMN source TEXT NOT NULL DEFAULT 'conversation' CHECK(source IN ('conversation','group'))`); err != nil {
			return err
		}
	}
	if taskKeys == 2 {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS tasks_assistant_source_message`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX tasks_assistant_source_message ON tasks(assistant_id,source,source_message_id) WHERE source_message_id<>''`); err != nil {
			return err
		}
	}
	for _, statement := range []string{
		`CREATE INDEX IF NOT EXISTS bot_inbox_v14_oldest ON bot_inbox(assistant_id,source,created_at,message_id)`,
		`CREATE TRIGGER IF NOT EXISTS bot_inbox_group_insert BEFORE INSERT ON bot_inbox
			WHEN NEW.source='group' AND NOT EXISTS(SELECT 1 FROM group_messages WHERE id=NEW.message_id AND group_id=NEW.group_id)
			BEGIN SELECT RAISE(ABORT,'group inbox message missing'); END`,
		`CREATE TABLE IF NOT EXISTS puck_settings(key TEXT PRIMARY KEY,value TEXT NOT NULL)`,
		`INSERT INTO puck_settings VALUES('group_relay_enabled','1') ON CONFLICT(key) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS group_relay_chains (
			id TEXT PRIMARY KEY,group_id TEXT NOT NULL REFERENCES groups(id),chain_key TEXT NOT NULL,
			hop_count INTEGER NOT NULL DEFAULT 0,idle_hops INTEGER NOT NULL DEFAULT 0,hop_cap INTEGER NOT NULL,
			status TEXT NOT NULL CHECK(status IN ('active','stopped')),last_message_id TEXT NOT NULL DEFAULT '',
			last_assistant_id TEXT NOT NULL DEFAULT '',last_output TEXT NOT NULL DEFAULT 'none',
			created_at TEXT NOT NULL,updated_at TEXT NOT NULL,UNIQUE(group_id,chain_key))`,
		`CREATE INDEX IF NOT EXISTS group_relay_chains_status ON group_relay_chains(group_id,status)`,
		`CREATE TABLE IF NOT EXISTS group_message_context (
			message_id TEXT PRIMARY KEY REFERENCES group_messages(id),group_id TEXT NOT NULL REFERENCES groups(id),
			chain_key TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS group_posts (
			wake_id TEXT PRIMARY KEY,assistant_id TEXT NOT NULL,result_json TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS task_group_context (
			task_id TEXT PRIMARY KEY REFERENCES tasks(task_id) ON DELETE CASCADE,group_id TEXT NOT NULL REFERENCES groups(id),
			message_id TEXT NOT NULL REFERENCES group_messages(id),chain_key TEXT NOT NULL DEFAULT '')`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
