package puck

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func Test0152P2ExpiryConditionalUpdatePredicates(t *testing.T) {
	for _, condition := range []string{"used", "rejected", "expired", "not_due", "boundary", "past_due"} {
		t.Run(condition, func(t *testing.T) {
			store, ctx := newAuthorizationFixture(t)
			now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
			auth := approvedRepoAuthorization(t, store, &now, "expiry-predicate")
			status := "approved"
			at := auth.ExpiresAt
			switch condition {
			case "used", "rejected", "expired":
				status = condition
			case "not_due":
				at = at.Add(-time.Millisecond)
			case "past_due":
				at = at.Add(time.Millisecond)
			}
			if _, err := store.db.ExecContext(ctx, `UPDATE authorizations SET status=? WHERE id=?`, status, auth.ID); err != nil {
				t.Fatal(err)
			}
			auth.Status = status
			tx, err := store.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			expireErr := expireAuthorizationTx(ctx, tx, store, auth, at, "")
			terminal := condition == "used" || condition == "rejected" || condition == "expired"
			if terminal && !errors.Is(expireErr, ErrAuthorizationConsumed) || !terminal && expireErr != nil {
				t.Fatalf("expiry accepted an invalid state or rejected a valid deadline: condition=%s err=%v", condition, expireErr)
			}
			var actual string
			if err := tx.QueryRowContext(ctx, `SELECT status FROM authorizations WHERE id=?`, auth.ID).Scan(&actual); err != nil {
				t.Fatal(err)
			}
			expected := status
			if condition == "boundary" || condition == "past_due" {
				expected = "expired"
			}
			if actual != expected {
				t.Fatalf("expiry changed row for %s: got=%s want=%s", condition, actual, expected)
			}
		})
	}
}

func Test0152P2FrozenActionHashRecheckedInsideTransaction(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	id := fixture.pendingDecision(t, "request_authorization:deploy")
	ctx := context.Background()
	auth, err := fixture.module.store.Authorization(ctx, fixture.id, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.module.store.db.ExecContext(ctx, `UPDATE authorizations SET action_hash='changed-after-read' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.decideStoredAuthorization(ctx, auth, "approve_once", "fixture"); !errors.Is(err, ErrActionChanged) {
		t.Fatalf("stale action hash was not reported as changed: %v", err)
	}
	stored, err := fixture.module.store.Authorization(ctx, fixture.id, id)
	if err != nil || stored.Status != "pending" || fixture.wakeCount(t, "approve_once") != 0 {
		t.Fatal("stale decision changed authorization or enqueued a wake")
	}
}

func Test0152P2AuthorizationEnvelopeTemplateFields(t *testing.T) {
	auth := Authorization{ID: "fixture-authorization", Decision: "approve_once", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, Tag: "v1", HeadSHA: fixtureSHA, Target: strings.Repeat("a", 40), GroupID: "fixture-group", ChainKey: "fixture-chain", GroupMessageID: "fixture-message"}
	expected := map[string]any{"source": "authorization", "authorizationId": auth.ID, "decision": auth.Decision, "actionType": auth.ActionType, "repo": auth.Repo, "pullRequest": float64(27), "tag": auth.Tag, "headSha": auth.HeadSHA, "target": auth.Target, "groupId": auth.GroupID, "chainKey": auth.ChainKey, "groupMessageId": auth.GroupMessageID}
	for _, version := range []int{14, 15} {
		envelope := authorizationEnvelope(Assistant{ID: "fixture-assistant", ToolsetVersion: version}, auth)
		lines := strings.Split(envelope, "\n")
		var actual map[string]any
		if len(lines) < 2 || json.Unmarshal([]byte(lines[1]), &actual) != nil || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("authorization envelope has missing or renamed fields for toolset %d", version)
		}
		if version == 14 && strings.Contains(envelope, "repoAuthorization") {
			t.Fatal("legacy envelope contains an unsupported tool field")
		}
	}
}

func Test0152P2ExpiryRearmedByEachRepositoryWrite(t *testing.T) {
	for _, phase := range []string{"pending", "rule", "approval"} {
		t.Run(phase, func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			ctx := context.Background()
			if phase == "rule" {
				if _, err := fixture.module.store.UpsertAuthorizationRule(ctx, AuthorizationRule{ID: "fixture-rule", AssistantID: fixture.id, ActionType: "repo:squash_merge", Repo: "owner/repo"}); err != nil {
					t.Fatal(err)
				}
			}
			id, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
			if id == "" || phase == "rule" && err != nil {
				t.Fatal("authorization write failed")
			}
			if phase == "approval" {
				fixture.clock.advance(fixture.clock.Now().Add(time.Minute))
				auth, err := fixture.module.store.Authorization(ctx, fixture.id, id)
				if err != nil {
					t.Fatal(err)
				}
				if err := fixture.module.decideStoredAuthorization(ctx, auth, "approve_once", "fixture"); err != nil {
					t.Fatal(err)
				}
			}
			auth, err := fixture.module.store.Authorization(ctx, fixture.id, id)
			if err != nil {
				t.Fatal(err)
			}
			fixture.module.authorizationMu.Lock()
			timer, ok := fixture.module.authorizationTimer.(*fixtureWakeTimer)
			fixture.clock.mu.Lock()
			armed := ok && timer != nil && !timer.stopped && timer.at.Equal(time.UnixMilli(auth.ExpiresAtMS))
			fixture.clock.mu.Unlock()
			fixture.module.authorizationMu.Unlock()
			if !armed {
				t.Fatalf("%s did not arm the new persisted deadline", phase)
			}
		})
	}
}
