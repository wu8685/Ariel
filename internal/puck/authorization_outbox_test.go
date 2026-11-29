package puck

import (
	"context"
	"testing"
)

// Test0152P2DecisionWakeIsWrittenInsideDecideTransaction pins the outbox
// guarantee: a decision that commits must have committed its wake in the same
// transaction. A failing wake write is injected with a SQLite trigger; the
// decision must then roll back completely (authorization and card stay
// pending, no wake), so no approved authorization can exist without its wake.
func Test0152P2DecisionWakeIsWrittenInsideDecideTransaction(t *testing.T) {
	for _, decision := range []string{"approve_once", "approve_always", "reject"} {
		t.Run(decision, func(t *testing.T) {
			ctx := context.Background()
			fixture, id := pendingDecisionFixture(t, decision)
			db := fixture.module.store.db
			if _, err := db.ExecContext(ctx, `CREATE TRIGGER test_fail_decision_wake BEFORE INSERT ON brain_wakes
				WHEN NEW.task_key LIKE 'authorization:%'
				BEGIN SELECT RAISE(ABORT, 'injected decision wake write failure'); END`); err != nil {
				t.Fatal(err)
			}
			auth, err := fixture.module.store.Authorization(ctx, fixture.id, id)
			if err != nil {
				t.Fatal(err)
			}
			if err := fixture.module.decideStoredAuthorization(ctx, auth, decision, "brain-a"); err == nil {
				t.Fatal("decision succeeded although its wake could not be written")
			}
			stored, err := fixture.module.store.Authorization(ctx, fixture.id, id)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Status != "pending" || fixture.wakeCount(t, decision) != 0 || mustRuleCount(t, fixture.module.store) != 0 {
				t.Fatalf("decision committed without its wake: status=%s wakes=%d", stored.Status, fixture.wakeCount(t, decision))
			}
			var cardState string
			if err := db.QueryRowContext(ctx, `SELECT json_extract(card_json,'$.cardState') FROM conversation_messages WHERE id=?`, "authorization-card:"+id).Scan(&cardState); err != nil || cardState != "pending" {
				t.Fatalf("card finalized without wake: state=%s err=%v", cardState, err)
			}
			if _, err := db.ExecContext(ctx, `DROP TRIGGER test_fail_decision_wake`); err != nil {
				t.Fatal(err)
			}
			if err := fixture.module.decideStoredAuthorization(ctx, auth, decision, "brain-a"); err != nil {
				t.Fatal(err)
			}
			if fixture.wakeCount(t, decision) != 1 {
				t.Fatal("retry did not enqueue exactly one decision wake")
			}
		})
	}
}
