package puck

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"
)

func Test0152P2DecisionConditionalUpdatePredicates(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "authorization_decision.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var statement string
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(literal.Value)
		if err == nil && strings.HasPrefix(value, "UPDATE authorizations SET status=?,decision=?") {
			if statement != "" {
				t.Fatal("decision has more than one candidate conditional UPDATE")
			}
			statement = value
		}
		return true
	})
	if statement == "" {
		t.Fatal("missing atomic decision UPDATE")
	}
	for _, condition := range []string{"id", "assistant", "approved", "rejected", "used", "expired", "hash", "deadline", "valid"} {
		t.Run(condition, func(t *testing.T) {
			fixture := newPolicyFixture(t, "ask")
			authID := fixture.pendingDecision(t, "request_authorization:deploy")
			ctx := context.Background()
			auth, err := fixture.module.store.Authorization(ctx, fixture.id, authID)
			if err != nil {
				t.Fatal(err)
			}
			now := fixture.clock.Now()
			inputID, inputAssistant := auth.ID, auth.AssistantID
			switch condition {
			case "id":
				inputID = "absent-authorization"
			case "assistant":
				inputAssistant = "other-assistant"
			case "approved", "rejected", "used", "expired":
				_, err = fixture.module.store.db.ExecContext(ctx, "UPDATE authorizations SET status=? WHERE id=?", condition, auth.ID)
			case "hash":
				_, err = fixture.module.store.db.ExecContext(ctx, "UPDATE authorizations SET action_hash=? WHERE id=?", "different-hash", auth.ID)
			case "deadline":
				_, err = fixture.module.store.db.ExecContext(ctx, "UPDATE authorizations SET expires_at_ms=? WHERE id=?", now.UnixMilli(), auth.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			tx, err := fixture.module.store.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			result, err := tx.ExecContext(ctx, statement, "approved", "approve_once", nowText(now), "approved", nowText(now), "approved", nowText(now), "approved", now.UnixMilli(), "approved", now.Add(authorizationUseTTL).UnixMilli(), inputAssistant, inputID, auth.ActionHash, now.UnixMilli())
			if err != nil {
				t.Fatal(err)
			}
			affected, err := result.RowsAffected()
			if err != nil {
				t.Fatal(err)
			}
			expected := int64(0)
			if condition == "valid" {
				expected = 1
			}
			if affected != expected {
				t.Fatalf("decision UPDATE accepted invalid %s predicate: affected=%d want=%d", condition, affected, expected)
			}
		})
	}
}

func Test0152P2DecisionRejectsReleaseAttachments(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	result := fixture.execute(t, "start_task", mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "fixture", "prompt": "gh release create stable asset.zip -R owner/repo --target " + fixtureSHA}))
	if result.AuthorizationID == "" {
		t.Fatal("release attachment did not create a rejection-only card")
	}
	ctx := context.Background()
	auth, err := fixture.module.store.Authorization(ctx, fixture.id, result.AuthorizationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.decideStoredAuthorization(ctx, auth, "approve_once", "fixture"); !errors.Is(err, ErrAuthorizationScopeInvalid) {
		t.Fatalf("release attachment approval was not rejected: %v", err)
	}
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, auth.ID)
	if err != nil || stored.Status != "pending" || len(fixture.bridge.callsTo("thread.bootstrap")) != 0 {
		t.Fatal("forbidden approval changed the card or forwarded execution")
	}
	if err := fixture.module.decideStoredAuthorization(ctx, auth, "reject", "fixture"); err != nil {
		t.Fatal(err)
	}
}

func Test0152P2DecisionOutboxConflictKeepsSingleWake(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	authID := fixture.pendingDecision(t, "request_authorization:deploy")
	ctx := context.Background()
	auth, err := fixture.module.store.Authorization(ctx, fixture.id, authID)
	if err != nil {
		t.Fatal(err)
	}
	key := "authorization:" + authID + ":approve_once"
	wake := BrainWake{ID: "existing-outbox-wake", AssistantID: fixture.id, TaskKey: key, DedupeKey: key, Status: "approve_once", NotBefore: fixture.clock.Now(), CreatedAt: fixture.clock.Now()}
	if err := fixture.module.store.UpsertBrainWake(ctx, wake); err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.decideStoredAuthorization(ctx, auth, "approve_once", "fixture"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := fixture.module.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key=? AND id=?", fixture.id, key, wake.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("conflicting outbox insertion replaced or duplicated the durable wake")
	}
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, auth.ID)
	if err != nil || stored.Status != "approved" {
		t.Fatal("idempotent outbox conflict rolled back the decision")
	}
}

func Test0152P2DeletedWakeDoesNotRetainRetry(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	authID := fixture.pendingDecision(t, "request_authorization:deploy")
	ctx := context.Background()
	auth, err := fixture.module.store.Authorization(ctx, fixture.id, authID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.decideStoredAuthorization(ctx, auth, "approve_once", "fixture"); err != nil {
		t.Fatal(err)
	}
	wake, err := fixture.module.store.BrainWakeByTask(ctx, fixture.id, "authorization:"+authID+":approve_once")
	if err != nil {
		t.Fatal(err)
	}
	fixture.module.setBrainReadyForTest(true)
	fixture.bridge.turnFailures = 1
	fixture.bridge.turnFailureCode = "PUCK_UNAVAILABLE"
	fixture.module.expireBeforeAuthorizationRequeue = true
	fixture.module.advanceAuthorizationClockForTest = func() {
		fixture.clock.advance(fixture.clock.Now().Add(authorizationUseTTL + time.Millisecond))
		if err := fixture.module.expireDueAuthorizations(ctx); err != nil {
			t.Error(err)
		}
	}
	fixture.module.wakeMu.Lock()
	fixture.module.authorizationWakeRetries = map[string]uint8{wake.ID: 2}
	delivered := fixture.module.deliverAuthorizationWakeLocked(ctx, wake)
	_, retryExists := fixture.module.authorizationWakeRetries[wake.ID]
	fixture.module.wakeMu.Unlock()
	if delivered || retryExists || fixture.wakeCount(t, "approve_once") != 0 {
		t.Fatal("a deleted approval wake retained retry state or returned to the queue")
	}
}

func Test0152P2InterruptedAuthorizationWakeCannotBeReinserted(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	ctx := context.Background()
	assistant, err := fixture.module.store.Assistant(ctx, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	wake := BrainWake{ID: "deleted-authorization-wake", AssistantID: fixture.id, TaskKey: "authorization:fixture:approve_once", DedupeKey: "authorization:fixture:approve_once", Status: "approve_once", NotBefore: fixture.clock.Now(), CreatedAt: fixture.clock.Now()}
	fixture.module.setPending(assistant, "previous-turn", "source-group-message", "previous-response", fixture.clock.Now(), false, "source-group")
	fixture.module.pendingMu.Lock()
	pending := fixture.module.pending[fixture.id]
	pending.wake = wake
	fixture.module.pending[fixture.id] = pending
	fixture.module.pendingMu.Unlock()
	response := fixture.module.Handle(ctx, "puck.message.send", mustJSON(map[string]any{"assistantId": fixture.id, "clientMessageId": "interrupt-fixture", "text": "fixture"}))
	if response.Error != nil {
		t.Fatalf("interrupt fixture failed: %s", response.Error.Code)
	}
	var count int
	if err := fixture.module.store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM brain_wakes WHERE id=?", wake.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal("interruption reinserted a deleted authorization wake")
	}
}

func Test0152P2ExpiryPrecedesUnavailableApprovalScope(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	ctx := context.Background()
	action := FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy", DeviceID: "removed-execution-device", CWD: "/work", Arguments: mustJSON(map[string]any{"action": "deploy", "reason": "fixture"})}
	service := NewAuthorizationService(fixture.module.store)
	auth, err := service.Request(ctx, fixture.id, action, []string{"B5"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.store.UpsertMessage(ctx, Message{ID: "authorization-card:" + auth.ID, AssistantID: fixture.id, Role: "assistant", Kind: "authorization", CardJSON: `{"cardState":"pending"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.module.store.db.ExecContext(ctx, "UPDATE authorizations SET expires_at_ms=? WHERE id=?", fixture.clock.Now().UnixMilli(), auth.ID); err != nil {
		t.Fatal(err)
	}
	response := fixture.module.Handle(ctx, "puck.authorization.decide", mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": auth.ID, "decision": "approve_always"}))
	if response.Error == nil || response.Error.Code != "AUTHORIZATION_EXPIRED" {
		t.Fatal("expired authorization was handled as a new approval scope check")
	}
	if fixture.wakeCount(t, "expired") != 1 {
		t.Fatal("expired approval request did not enqueue its conclusion inline")
	}
}

func Test0152P2ExpiryEmitsWakeOnlyForCardDecisions(t *testing.T) {
	for _, kind := range []string{"card_decision", "rule_decision", "execution"} {
		t.Run(kind, func(t *testing.T) {
			fixture := newPolicyFixture(t, "ask")
			ctx := context.Background()
			expected := 0
			switch kind {
			case "card_decision":
				fixture.pendingDecision(t, "request_authorization:deploy")
				expected = 1
			case "rule_decision":
				now := fixture.clock.Now()
				approvedRepoAuthorization(t, fixture.module.store, &now, "rule-expiry-fixture")
			case "execution":
				service := NewAuthorizationService(fixture.module.store)
				if _, err := service.Request(ctx, fixture.id, FrozenAction{Tool: "start_task", Arguments: mustJSON(map[string]any{"prompt": "fixture"})}, []string{"B5"}, authorizationPendingTTL); err != nil {
					t.Fatal(err)
				}
			}
			fixture.clock.advance(fixture.clock.Now().Add(authorizationPendingTTL + authorizationUseTTL))
			if err := fixture.module.expireDueAuthorizations(ctx); err != nil {
				t.Fatal(err)
			}
			if count := fixture.wakeCount(t, "expired"); count != expected {
				t.Fatalf("expired wake count=%d want=%d", count, expected)
			}
		})
	}
}

func Test0152P2AuthorizationWakeSuspensionBypassDoesNotQueryDB(t *testing.T) {
	store, ctx := newAuthorizationFixture(t)
	connection, err := store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	suspended, err := store.groupTaskWakeSuspended(bounded, BrainWake{TaskKey: "authorization:fixture:approve_once"})
	if err != nil || suspended {
		t.Fatal("authorization wake consulted task suspension instead of taking the prefix bypass")
	}
}
