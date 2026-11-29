package puck

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createSchema14Fixture(t *testing.T, path string) {
	t.Helper()
	createLegacySchemaFixture(t, path, 14)
}

func createLegacySchemaFixture(t *testing.T, path string, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &Store{db: db}
	migrateToVersionForTest = version
	defer func() { migrateToVersionForTest = 0 }()
	if err := store.migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func schemaSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var builder strings.Builder
	tables, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tableNames []string
	for tables.Next() {
		var table string
		if err := tables.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tableNames = append(tableNames, table)
	}
	if err := tables.Err(); err != nil {
		t.Fatal(err)
	}
	tables.Close()
	for _, table := range tableNames {
		rows, err := db.Query(`SELECT type,name,tbl_name,sql FROM sqlite_master WHERE tbl_name=? ORDER BY type,name`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var kind, name, tableName string
			var statement sql.NullString
			if err := rows.Scan(&kind, &name, &tableName, &statement); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&builder, "%s|%s|%s|%s\n", kind, name, tableName, statement.String)
		}
		rows.Close()
		for _, pragma := range []string{"index_list", "foreign_key_list"} {
			rows, err := db.Query("PRAGMA " + pragma + "(" + table + ")")
			if err != nil {
				t.Fatal(err)
			}
			columns, _ := rows.Columns()
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for index := range values {
				pointers[index] = &values[index]
			}
			for rows.Next() {
				if err := rows.Scan(pointers...); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(&builder, "%s(%s)=%v\n", pragma, table, values)
			}
			rows.Close()
		}
	}
	return builder.String()
}

func TestMigrate14To15PreservesRulesAndEnforcesCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "puck.db")
	createSchema14Fixture(t, path)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO assistants(id,name,brain_device_id,brain_cwd,toolset_version,allowed_scope,policy,status,created_at,updated_at) VALUES('assistant-a','A','brain','/brain',14,'{}','{}','ready','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO authorization_rules VALUES('rule-a','assistant-a','request_authorization:deploy','exec-a','/work','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 107; index++ {
		status := "consumed"
		if index%3 == 0 {
			status = "pending"
		}
		if _, err := db.Exec(`INSERT INTO authorizations(id,assistant_id,action_json,action_hash,rules_hit,status,expires_at,created_at) VALUES(?,?,?,?,?,?,?,?)`, fmt.Sprintf("auth-%03d", index), "assistant-a", `{"tool":"request_authorization"}`, fmt.Sprintf("hash-%03d", index), "[]", status, "2026-11-28T12:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	module, err := NewModuleWithClock(filepath.Dir(path), &fakeModuleBridge{}, &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	store := module.store
	var version, count, used, expired int
	if err := store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 15 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM authorization_rules WHERE id='rule-a' AND device_id='exec-a' AND cwd_root='/work' AND repo=''`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("legacy rule count=%d err=%v", count, err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE status='used'`).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE status='expired'`).Scan(&expired); err != nil {
		t.Fatal(err)
	}
	if used+expired != 107 || used == 0 || expired == 0 {
		t.Fatalf("used=%d expired=%d", used, expired)
	}
	if _, err := store.db.Exec(`INSERT INTO authorization_rules(id,assistant_id,action_type,device_id,cwd_root,repo,created_at) VALUES('bad','assistant-a','repo:squash_merge','exec','/work','owner/repo','2026-01-01T00:00:00Z')`); err == nil {
		t.Fatal("invalid repository rule passed CHECK")
	}
	var integrity string
	if err := store.db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity=%s err=%v", integrity, err)
	}
	rows, err := store.db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("migration left a foreign key violation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaFreshEqualsMigrated15(t *testing.T) {
	fresh, err := OpenStore(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	want := schemaSnapshot(t, fresh.db)
	for _, from := range []int{13, 14} {
		t.Run(fmt.Sprintf("from_%d", from), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "old.db")
			createLegacySchemaFixture(t, path, from)
			if from == 13 {
				db, err := sql.Open("sqlite", "file:"+path)
				if err != nil {
					t.Fatal(err)
				}
				var groupRelayTables int
				if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='group_relay_chains'`).Scan(&groupRelayTables); err != nil {
					t.Fatal(err)
				}
				db.Close()
				if groupRelayTables != 0 {
					t.Fatal("schema 13 fixture already contains schema 14 tables")
				}
			}
			migrated, err := OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer migrated.Close()
			if got := schemaSnapshot(t, migrated.db); got != want {
				t.Fatalf("DDL differs\nwant:\n%s\ngot:\n%s", want, got)
			}
		})
	}
}

func Test0152P2Schema15RequiredColumnsAndIndexes(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	authorizationColumns := []string{"kind", "issued_by", "rule_id", "decision", "action_type", "repo", "tag", "head_sha", "target", "pull_request", "b7", "group_id", "chain_key", "group_message_id", "expires_at_ms", "approved_at", "used_at", "used_at_ms", "claim_token", "claimed_tool"}
	for _, column := range authorizationColumns {
		t.Run("authorization_column_"+column, func(t *testing.T) {
			var count int
			if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('authorizations') WHERE name=?`, column).Scan(&count); err != nil || count != 1 {
				t.Fatalf("authorizations.%s count=%d err=%v", column, count, err)
			}
		})
	}
	for _, column := range []string{"repo", "host"} {
		t.Run("rule_column_"+column, func(t *testing.T) {
			var count int
			if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('authorization_rules') WHERE name=?`, column).Scan(&count); err != nil || count != 1 {
				t.Fatalf("authorization_rules.%s count=%d err=%v", column, count, err)
			}
		})
	}
	indexes := map[string]string{
		"authorizations_pending_source_action": "action_hash",
		"authorizations_expiry":                "expires_at_ms",
		"authorizations_rule":                  "rule_id",
		"authorizations_assistant":             "assistant_id",
		"authorization_rules_assistant":        "created_at",
	}
	for index, column := range indexes {
		t.Run("index_"+index, func(t *testing.T) {
			var count int
			if err := store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master JOIN pragma_index_info(sqlite_master.name) WHERE sqlite_master.type='index' AND sqlite_master.name=? AND pragma_index_info.name=?`, index, column).Scan(&count); err != nil || count != 1 {
				t.Fatalf("index=%s column=%s count=%d err=%v", index, column, count, err)
			}
		})
	}
	var oldPendingIndex, foreignKeys, ruleUniques int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='authorizations_pending_source_message'`).Scan(&oldPendingIndex); err != nil || oldPendingIndex != 0 {
		t.Fatalf("legacy pending index=%d err=%v", oldPendingIndex, err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_list('authorization_rules') WHERE "table"='assistants' AND "from"='assistant_id'`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("rule foreign keys=%d err=%v", foreignKeys, err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_index_list('authorization_rules') AS list JOIN pragma_index_info(list.name) AS info WHERE list."unique"=1 AND info.name='repo'`).Scan(&ruleUniques); err != nil || ruleUniques != 1 {
		t.Fatalf("repository rule unique constraints=%d err=%v", ruleUniques, err)
	}
	var pendingUnique int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_index_list('authorizations') AS list JOIN pragma_index_info(list.name) AS info WHERE list.name='authorizations_pending_source_action' AND list."unique"=1 AND info.name='action_hash'`).Scan(&pendingUnique); err != nil || pendingUnique != 1 {
		t.Fatalf("pending action hash unique=%d err=%v", pendingUnique, err)
	}
	var check string
	if err := store.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='authorization_rules'`).Scan(&check); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"CHECK", "action_type LIKE 'repo:%'", "repo = ''", "device_id = ''", "cwd_root = ''"} {
		if !strings.Contains(check, required) {
			t.Errorf("authorization_rules DDL lacks %q", required)
		}
	}
}

func TestMigrate14To15FaultInjection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "count.db")
	createSchema14Fixture(t, path)
	seedMigrationData := func(path string) {
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`INSERT INTO assistants(id,name,brain_device_id,brain_cwd,toolset_version,allowed_scope,policy,status,created_at,updated_at) VALUES('assistant-a','A','brain','/brain',14,'{}','{}','ready','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO authorization_rules VALUES('rule-a','assistant-a','request_authorization:deploy','exec-a','/work','2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO authorizations(id,assistant_id,action_json,action_hash,rules_hit,status,expires_at,created_at) VALUES('auth-a','assistant-a','{"tool":"request_authorization"}','hash-a','[]','pending','2026-11-28T12:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
	}
	seedMigrationData(path)
	last := 0
	for step := 1; ; step++ {
		migrationFaultAfterStep = step
		store, err := OpenStore(path)
		migrationFaultAfterStep = 0
		if err == nil {
			last = step - 1
			store.Close()
			break
		}
		if step > 100 {
			t.Fatal("migration did not reach its final step")
		}
	}
	for step := 1; step <= last; step++ {
		t.Run(fmt.Sprintf("step_%d", step), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fault.db")
			createSchema14Fixture(t, path)
			seedMigrationData(path)
			before := rawSchemaAndDataSnapshot(t, path)
			migrationFaultAfterStep = step
			_, err := OpenStore(path)
			migrationFaultAfterStep = 0
			if err == nil {
				t.Fatal("fault was not injected")
			}
			db, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			var version int
			if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 14 {
				t.Fatalf("version=%d err=%v", version, err)
			}
			if after := rawSchemaAndDataSnapshot(t, path); before != after {
				t.Fatalf("migration rolled back partially at step %d/%d", step, last)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			store, err := OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			store.Close()
		})
	}
}

func rawSchemaAndDataSnapshot(t *testing.T, path string) string {
	t.Helper()
	return rawSchemaSnapshot(t, path) + rowsSnapshot(t, path, `SELECT id,assistant_id,action_type,device_id,cwd_root,created_at FROM authorization_rules ORDER BY id`) + rowsSnapshot(t, path, `SELECT id,assistant_id,action_json,action_hash,rules_hit,status,expires_at,COALESCE(decided_at,''),created_at FROM authorizations ORDER BY id`)
}

func rowsSnapshot(t *testing.T, path, query string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, _ := rows.Columns()
	values := make([]any, len(columns))
	pointers := make([]any, len(columns))
	for index := range values {
		pointers[index] = &values[index]
	}
	var result strings.Builder
	for rows.Next() {
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&result, "%v\n", values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result.String()
}

func rawSchemaSnapshot(t *testing.T, source any) string {
	t.Helper()
	var db *sql.DB
	switch value := source.(type) {
	case string:
		opened, err := sql.Open("sqlite", "file:"+value)
		if err != nil {
			t.Fatal(err)
		}
		db = opened
		t.Cleanup(func() { _ = opened.Close() })
	case *sql.DB:
		db = value
	default:
		t.Fatal("unknown snapshot source")
	}
	rows, err := db.Query(`SELECT type,name,tbl_name,COALESCE(sql,'') FROM sqlite_master ORDER BY type,name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result strings.Builder
	for rows.Next() {
		var typ, name, table, statement string
		if err := rows.Scan(&typ, &name, &table, &statement); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&result, "%s|%s|%s|%s\n", typ, name, table, statement)
	}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&result, "version=%d\n", version)
	return result.String()
}

func TestMigrate14To15ExpiresInFlightAuthorizations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inflight.db")
	createSchema14Fixture(t, path)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"assistant-a", "deleted"} {
		if _, err := db.Exec(`INSERT INTO assistants(id,name,brain_device_id,brain_cwd,toolset_version,allowed_scope,policy,status,deleted_at,created_at,updated_at) VALUES(?,?,?, '/brain',14,'{}','{}',?,?,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, id, id, "brain", map[string]any{"assistant-a": "ready", "deleted": "deleted"}[id], map[string]any{"assistant-a": nil, "deleted": "2026-01-01T00:00:00Z"}[id]); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct{ id, assistant, action, status string }{
		{"pending-decision", "assistant-a", `{"tool":"request_authorization"}`, "pending"},
		{"approved-decision", "assistant-a", `{"tool":"request_authorization"}`, "approved"},
		{"pending-execution", "assistant-a", `{"tool":"start_task"}`, "pending"},
		{"deleted-decision", "deleted", `{"tool":"request_authorization"}`, "pending"},
		{"already-expired-decision", "assistant-a", `{"tool":"request_authorization"}`, "expired"},
	} {
		if _, err := db.Exec(`INSERT INTO authorizations(id,assistant_id,action_json,action_hash,rules_hit,status,expires_at,created_at) VALUES(?,?,?,?,?,?,?,?)`, row.id, row.assistant, row.action, "hash", "[]", row.status, "2026-11-28T12:00:00Z", "2026-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct{ id, assistant string }{
		{"pending-decision", "assistant-a"}, {"approved-decision", "assistant-a"}, {"pending-execution", "assistant-a"},
	} {
		if _, err := db.Exec(`INSERT INTO conversation_messages(id,assistant_id,role,kind,text,card_json,created_at) VALUES(?,?,'assistant','authorization','','{}','2026-01-01T00:00:00Z')`, "authorization-card:"+row.id, row.assistant); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var expired, wakes int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE status='expired'`).Scan(&expired); err != nil || expired != 5 {
		t.Fatalf("expired=%d err=%v", expired, err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE task_key IN ('authorization:pending-decision:expired','authorization:approved-decision:expired') AND summary='schema_upgrade'`).Scan(&wakes); err != nil || wakes != 2 {
		t.Fatalf("schema wakes=%d err=%v", wakes, err)
	}
	var expiredCards, executionWakes int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM conversation_messages WHERE id LIKE 'authorization-card:%' AND json_extract(card_json,'$.cardState')='expired'`).Scan(&expiredCards); err != nil || expiredCards != 3 {
		t.Fatalf("expired cards=%d err=%v", expiredCards, err)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE task_key='authorization:pending-execution:expired'`).Scan(&executionWakes); err != nil || executionWakes != 0 {
		t.Fatalf("execution wakes=%d err=%v", executionWakes, err)
	}
	var unrelatedWakes int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE task_key IN ('authorization:already-expired-decision:expired','authorization:deleted-decision:expired')`).Scan(&unrelatedWakes); err != nil || unrelatedWakes != 0 {
		t.Fatalf("preexisting or deleted decision wakes=%d err=%v", unrelatedWakes, err)
	}
	var retained int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE task_key IN ('authorization:pending-decision:expired','authorization:approved-decision:expired')`).Scan(&retained); err != nil || retained != 2 {
		t.Fatalf("migration expiry was not persisted: wakes=%d err=%v", retained, err)
	}
	var duplicateExpiryWakes int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE task_key LIKE 'authorization:%:expired' AND summary='pending_expired'`).Scan(&duplicateExpiryWakes); err != nil || duplicateExpiryWakes != 0 {
		t.Fatalf("startup rewrote migrated decisions: wakes=%d err=%v", duplicateExpiryWakes, err)
	}
}
