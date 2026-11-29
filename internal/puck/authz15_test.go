package puck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func ReleaseAllowed(code string) bool {
	switch code {
	case "DEVICE_OFFLINE", "PROTOCOL_UNSUPPORTED", "EXECUTION_POLICY_UNENFORCEABLE", "UNAUTHORIZED", "RECURSION_DENIED", "OVERLOADED":
		return true
	default:
		return false
	}
}

func (s *Store) ExpireAuthorization(ctx context.Context, assistantID, authorizationID string, now time.Time, reason string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE authorizations SET status='expired',decision='expired',decided_at=? WHERE id=? AND assistant_id=? AND status IN ('pending','approved') AND expires_at_ms<=?`, nowText(now), authorizationID, assistantID, now.UnixMilli())
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrAuthorizationConsumed
	}
	s.markChanged()
	return nil
}

const fixtureSHA = "0123456789abcdef0123456789abcdef01234567"

func newAuthorizationFixture(t *testing.T) (*Store, context.Context) {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "puck.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	for _, id := range []string{"assistant-a", "assistant-b"} {
		if err := store.CreateAssistant(ctx, Assistant{ID: id, Name: id, BrainDeviceID: "brain-a", BrainCWD: "/brain", ToolsetVersion: 15, Status: "ready"}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	return store, ctx
}

func approvedRepoAuthorization(t *testing.T, store *Store, now *time.Time, id string) Authorization {
	t.Helper()
	action := FrozenAction{Tool: "request_authorization", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA, Arguments: []byte(`{"action":"squash_merge","repo":"owner/repo","pullRequest":27,"headSha":"` + fixtureSHA + `"}`)}
	a := Authorization{ID: id, AssistantID: "assistant-a", ActionJSON: string(mustJSON(action)), ActionHash: HashAction(action), RulesHit: "[]", Status: "approved", Kind: "decision", IssuedBy: "rule", RuleID: "rule-a", Decision: "rule", ActionType: action.ActionType, Repo: action.Repo, PullRequest: 27, HeadSHA: fixtureSHA, ExpiresAt: now.Add(30 * time.Minute), ExpiresAtMS: now.Add(30 * time.Minute).UnixMilli()}
	if err := store.InsertAuthorization(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertAuthorizationRule(context.Background(), AuthorizationRule{ID: "rule-a", AssistantID: "assistant-a", ActionType: action.ActionType, Repo: action.Repo}); err != nil {
		t.Fatal(err)
	}
	return a
}

func Test0152P2AuthorizationStateMachine(t *testing.T) {
	store, ctx := newAuthorizationFixture(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	service := NewAuthorizationService(store)
	service.now = func() time.Time { return now }
	action := FrozenAction{Tool: "request_authorization", ActionType: "repo:create_tag", Repo: "owner/repo", Tag: "v1", Target: fixtureSHA, Arguments: []byte(`{}`)}
	for _, decision := range []string{"approve_once", "reject"} {
		a, err := service.Request(ctx, "assistant-a", action, []string{"B7"}, 30*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.Decide(ctx, "assistant-a", a.ID, decision, a.ActionHash); err != nil {
			t.Fatal(err)
		}
		stored, _ := store.Authorization(ctx, "assistant-a", a.ID)
		want := "approved"
		if decision == "reject" {
			want = "rejected"
		}
		if stored.Status != want {
			t.Errorf("decision=%s status=%s", decision, stored.Status)
		}
		if err := service.Decide(ctx, "assistant-a", a.ID, "approve_once", a.ActionHash); !errors.Is(err, ErrAuthorizationConsumed) {
			t.Errorf("terminal state transition err=%v", err)
		}
	}
	a := approvedRepoAuthorization(t, store, &now, "auth-state-expire")
	now = a.ExpiresAt
	if err := store.ExpireAuthorization(ctx, "assistant-a", a.ID, now, "fake_clock"); err != nil {
		t.Fatal(err)
	}
	if err := store.ClaimAuthorization(ctx, "assistant-a", a.ID, RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: a.PullRequest, HeadSHA: a.HeadSHA}, "claim", "start_task"); !errors.Is(err, ErrAuthorizationExpired) {
		t.Fatalf("expired claim=%v", err)
	}
	now = now.Add(-time.Minute)
	b := approvedRepoAuthorization(t, store, &now, "auth-state-release")
	if err := store.ClaimAuthorization(ctx, "assistant-a", b.ID, RepoObject{ActionType: b.ActionType, Repo: b.Repo, PullRequest: b.PullRequest, HeadSHA: b.HeadSHA}, "claim-release", "start_task"); err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseAuthorization(ctx, "assistant-a", b.ID, "claim-release", now); err != nil {
		t.Fatal(err)
	}
}

func Test0152P2RuleIssuedAuthorizationPersisted(t *testing.T) {
	store, ctx := newAuthorizationFixture(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	if _, err := store.UpsertAuthorizationRule(ctx, AuthorizationRule{ID: "rule-a", AssistantID: "assistant-a", ActionType: "repo:squash_merge", Repo: "owner/repo"}); err != nil {
		t.Fatal(err)
	}
	service := NewAuthorizationService(store)
	service.now = func() time.Time { return now }
	issued, err := service.IssueRuleAuthorization(ctx, "assistant-a", "rule-a", RepoObject{ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA}, FrozenAction{Tool: "request_authorization", Arguments: []byte(`{}`), GroupID: "group-fixture", ChainKey: "chain-fixture", GroupMessageID: "message-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := store.Authorization(ctx, "assistant-a", issued.ID)
	if err != nil || stored.Status != "approved" || stored.IssuedBy != "rule" || stored.RuleID != "rule-a" || stored.Repo != "owner/repo" || stored.HeadSHA != fixtureSHA || stored.ExpiresAtMS != now.Add(30*time.Minute).UnixMilli() {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
	if stored.GroupID != "group-fixture" || stored.ChainKey != "chain-fixture" || stored.GroupMessageID != "message-fixture" {
		t.Fatal("rule-issued authorization lost frozen group context")
	}
}

func Test0152P2ConcurrentClaimForwardsOnce(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	now := fixture.clock.Now()
	a := Authorization{ID: "auth-concurrent", AssistantID: fixture.id, ActionJSON: string(mustJSON(FrozenAction{Tool: "request_authorization", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA, Arguments: []byte(`{}`)})), ActionHash: randomID("hash"), RulesHit: "[]", Status: "approved", Kind: "decision", IssuedBy: "card", Decision: "approve_once", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA, ExpiresAt: now.Add(30 * time.Minute), ExpiresAtMS: now.Add(30 * time.Minute).UnixMilli()}
	if err := fixture.module.store.InsertAuthorization(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	var successes, used, forwards atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result := fixture.startMerge(a.ID)
			switch result.Code {
			case "":
				if !result.Success {
					t.Errorf("claim result=%+v", result)
					return
				}
				successes.Add(1)
			case "AUTHORIZATION_USED":
				used.Add(1)
			default:
				t.Errorf("claim result=%+v assistant=%s", result, fixture.id)
			}
		}()
	}
	wg.Wait()
	forwards.Store(int32(len(fixture.bridge.callsTo("thread.bootstrap"))))
	if successes.Load() != 1 || used.Load() != 31 || forwards.Load() != 1 {
		t.Fatalf("success=%d used=%d forwards=%d", successes.Load(), used.Load(), forwards.Load())
	}
	var rows int
	if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE id=? AND status='used'`, a.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("used rows=%d err=%v", rows, err)
	}
}

func Test0152P2ClaimRejectsApprovedRowWithUsedReceipt(t *testing.T) {
	store, ctx := newAuthorizationFixture(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	auth := approvedRepoAuthorization(t, store, &now, "auth-used-receipt")
	if _, err := store.db.ExecContext(ctx, `UPDATE authorizations SET used_at=?,used_at_ms=? WHERE id=?`, nowText(now), now.UnixMilli(), auth.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.ClaimAuthorization(ctx, auth.AssistantID, auth.ID, auth.RepoObject(), "second-claim", "start_task"); !errors.Is(err, ErrAuthorizationConsumed) || err.Error() != "AUTHORIZATION_USED" {
		t.Fatalf("claim with an existing use receipt = %v", err)
	}
}

func Test0152P2ClaimRequiresRuleAfterDeleteWithoutRevoke(t *testing.T) {
	store, ctx := newAuthorizationFixture(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	auth := approvedRepoAuthorization(t, store, &now, "auth-deleted-rule")
	if _, err := store.db.ExecContext(ctx, `DELETE FROM authorization_rules WHERE id=?`, auth.RuleID); err != nil {
		t.Fatal(err)
	}
	if err := store.ClaimAuthorization(ctx, auth.AssistantID, auth.ID, auth.RepoObject(), "claim-after-delete", "start_task"); !errors.Is(err, ErrAuthorizationRevoked) {
		t.Fatalf("claim without an issuing rule = %v", err)
	}
}

func Test0152P2ClaimConditions(t *testing.T) {
	t.Run("tool_error_and_card_routing", func(t *testing.T) {
		for _, condition := range []string{"used", "expired", "revoked", "other_bot", "action", "repo", "pr", "sha", "tag", "target"} {
			t.Run(condition, func(t *testing.T) {
				fixture := newPolicyFixture(t, "full")
				now := fixture.clock.Now()
				auth := approvedRepoAuthorization(t, fixture.module.store, &now, "condition-"+condition)
				command := "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA
				want := "AUTHORIZATION_REQUIRED"
				switch condition {
				case "used":
					if err := fixture.module.store.ClaimAuthorization(context.Background(), fixture.id, auth.ID, auth.RepoObject(), "already-used", "start_task"); err != nil {
						t.Fatal(err)
					}
					want = "AUTHORIZATION_USED"
				case "expired":
					_, err := fixture.module.store.db.Exec(`UPDATE authorizations SET status='expired',decision='expired' WHERE id=?`, auth.ID)
					if err != nil {
						t.Fatal(err)
					}
					want = "AUTHORIZATION_EXPIRED"
				case "revoked":
					if err := fixture.module.store.RevokeAuthorizationRule(context.Background(), fixture.id, auth.RuleID); err != nil {
						t.Fatal(err)
					}
					want = "AUTHORIZATION_REVOKED"
				case "other_bot":
					if err := fixture.module.store.CreateAssistant(context.Background(), Assistant{ID: "other-bot", Name: "Other", BrainDeviceID: "brain-a", BrainCWD: "fixture", Status: "ready", ToolsetVersion: 15}); err != nil {
						t.Fatal(err)
					}
					if _, err := fixture.module.store.db.Exec(`UPDATE authorizations SET assistant_id='other-bot' WHERE id=?`, auth.ID); err != nil {
						t.Fatal(err)
					}
				case "action":
					command = "gh release create v1 -R owner/repo --target " + fixtureSHA
				case "repo":
					command = "gh pr merge 27 -R owner/other --squash --match-head-commit " + fixtureSHA
				case "pr":
					command = "gh pr merge 28 -R owner/repo --squash --match-head-commit " + fixtureSHA
				case "sha":
					command = "gh pr merge 27 -R owner/repo --squash --match-head-commit ffffffffffffffffffffffffffffffffffffffff"
				case "tag", "target":
					if _, err := fixture.module.store.db.Exec(`UPDATE authorizations SET action_type='repo:create_tag',pull_request=0,head_sha='',tag='v1',target=? WHERE id=?`, fixtureSHA, auth.ID); err != nil {
						t.Fatal(err)
					}
					command = "gh release create v2 -R owner/repo --target " + fixtureSHA
					if condition == "target" {
						command = "gh release create v1 -R owner/repo --target ffffffffffffffffffffffffffffffffffffffff"
					}
				}
				result := fixture.execute(t, "start_task", mustJSON(map[string]any{"deviceId": "exec-a", "cwd": "/work", "goal": "g", "prompt": command, "repoAuthorization": auth.ID}))
				if result.Code != want || len(fixture.bridge.callsTo("thread.bootstrap")) != 0 || len(fixture.bridge.callsTo("turn.start")) != 0 {
					t.Fatalf("condition=%s code=%s want=%s", condition, result.Code, want)
				}
				var cards int
				if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE b7=1`).Scan(&cards); err != nil {
					t.Fatal(err)
				}
				if want == "AUTHORIZATION_REQUIRED" {
					if cards != 1 || result.AuthorizationID == "" || result.AuthorizationID == auth.ID {
						t.Fatal("mismatch did not create exactly one independent B7 card")
					}
				} else if cards != 0 || result.AuthorizationID != auth.ID {
					t.Fatal("terminal authorization created a card or lost the original id")
				}
			})
		}
	})
	store, ctx := newAuthorizationFixture(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a := approvedRepoAuthorization(t, store, &now, "auth-conditions")
	tests := []struct {
		name, assistant string
		object          RepoObject
		want            error
	}{
		{"other_bot", "assistant-b", RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: 27, HeadSHA: fixtureSHA}, ErrAuthorizationConsumed},
		{"action", "assistant-a", RepoObject{ActionType: "repo:create_tag", Repo: a.Repo, Tag: "v1", Target: fixtureSHA}, ErrAuthorizationMismatch},
		{"repo", "assistant-a", RepoObject{ActionType: a.ActionType, Repo: "owner/other", PullRequest: 27, HeadSHA: fixtureSHA}, ErrAuthorizationMismatch},
		{"pr", "assistant-a", RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: 28, HeadSHA: fixtureSHA}, ErrAuthorizationMismatch},
		{"sha", "assistant-a", RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: 27, HeadSHA: "ffffffffffffffffffffffffffffffffffffffff"}, ErrAuthorizationMismatch},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := store.ClaimAuthorization(ctx, test.assistant, a.ID, test.object, randomID("claim"), "start_task"); !errors.Is(err, test.want) {
				t.Fatalf("claim=%v want=%v", err, test.want)
			}
		})
	}
	if err := store.ClaimAuthorization(ctx, "assistant-a", a.ID, RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: a.PullRequest, HeadSHA: a.HeadSHA}, "claim-a", "start_task"); err != nil {
		t.Fatal(err)
	}
	if err := store.ClaimAuthorization(ctx, "assistant-a", a.ID, RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: a.PullRequest, HeadSHA: a.HeadSHA}, "claim-b", "start_task"); !errors.Is(err, ErrAuthorizationConsumed) {
		t.Fatalf("second claim=%v", err)
	}
	b := approvedRepoAuthorization(t, store, &now, "auth-condition-tag")
	if err := store.ClaimAuthorization(ctx, "assistant-a", b.ID, RepoObject{ActionType: b.ActionType, Repo: b.Repo, Tag: "v1", Target: fixtureSHA}, "claim-tag", "start_task"); !errors.Is(err, ErrAuthorizationMismatch) {
		t.Fatalf("tag mismatch=%v", err)
	}
	now = b.ExpiresAt
	store.now = func() time.Time { return now }
	if err := store.ClaimAuthorization(ctx, "assistant-a", b.ID, RepoObject{ActionType: b.ActionType, Repo: b.Repo, PullRequest: b.PullRequest, HeadSHA: b.HeadSHA}, "claim-expiry", "start_task"); !errors.Is(err, ErrAuthorizationExpired) {
		t.Fatalf("expiry=%v", err)
	}
}

func Test0152P2ClaimBeforeForward(t *testing.T) {
	codes := []string{"", "DEVICE_OFFLINE", "PROTOCOL_UNSUPPORTED", "EXECUTION_POLICY_UNENFORCEABLE", "UNAUTHORIZED", "RECURSION_DENIED", "OVERLOADED", "OUTCOME_UNKNOWN", "PUCK_UNAVAILABLE", "AGENT_FOO"}
	for _, code := range codes {
		name := code
		if name == "" {
			name = "accepted"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			a := approvedRepoAuthorization(t, fixture.module.store, &now, "auth-before-forward")
			fixture.bridge.beforeForward = func(method string) {
				stored, err := fixture.module.store.Authorization(context.Background(), fixture.id, a.ID)
				if err != nil || stored.Status != "used" || stored.UsedAtMS == nil {
					t.Errorf("claim was not durable before Forward: %+v, %v", stored, err)
				}
			}
			fixture.bridge.bootstrapCode = code
			result := fixture.startMerge(a.ID)
			stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, a.ID)
			switch {
			case code == "":
				if !result.Success || stored.Status != "used" {
					t.Fatalf("accepted result=%+v stored=%+v", result, stored)
				}
			case ReleaseAllowed(code):
				if result.Code != code || stored.Status != "approved" {
					t.Fatalf("release result=%+v stored=%+v", result, stored)
				}
			default:
				if result.Code != code || stored.Status != "used" {
					t.Fatalf("nonrelease result=%+v stored=%+v", result, stored)
				}
			}
		})
	}
}

func Test0152P2ReleaseWhitelist(t *testing.T) {
	for _, test := range []struct {
		code    string
		release bool
	}{
		{"DEVICE_OFFLINE", true}, {"PROTOCOL_UNSUPPORTED", true}, {"EXECUTION_POLICY_UNENFORCEABLE", true},
		{"UNAUTHORIZED", true}, {"RECURSION_DENIED", true}, {"OVERLOADED", true},
		{"", false}, {"PUCK_UNAVAILABLE", false}, {"OUTCOME_UNKNOWN", false}, {"AGENT_FOO", false}, {"FEATURE_DISABLED", false}, {"INVALID_ARGUMENT", false},
	} {
		t.Run(fmt.Sprintf("%s_%t", test.code, test.release), func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			a := approvedRepoAuthorization(t, fixture.module.store, &now, randomID("auth"))
			fixture.bridge.bootstrapCode = test.code
			fixture.bridge.bootstrapReject = test.code == ""
			result := fixture.startMerge(a.ID)
			stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, a.ID)
			want := "used"
			if test.release {
				want = "approved"
			}
			if stored.Status != want || result.Code != "" && fmt.Sprint(result.Data["authorizationId"]) != a.ID {
				t.Fatalf("result=%+v status=%s", result, stored.Status)
			}
			expectedCode := test.code
			if expectedCode == "" {
				expectedCode = "PUCK_UNAVAILABLE"
			}
			if result.Code != expectedCode || result.AuthorizationID != a.ID {
				t.Fatalf("result code=%+v", result)
			}
			if !test.release && (!strings.Contains(result.Message, "GitHub") || !strings.Contains(result.Message, "核实")) {
				t.Fatal("unknown execution outcome lacks the verification instruction")
			}
			if test.code != "" {
				encoded, _ := json.Marshal(result.Data)
				if !json.Valid(encoded) {
					t.Fatal("invalid result data")
				}
			}
			if test.release {
				if stored.ExpiresAtMS != a.ExpiresAtMS {
					t.Fatalf("release extended expiry %d -> %d", a.ExpiresAtMS, stored.ExpiresAtMS)
				}
				if err := fixture.module.store.ClaimAuthorization(context.Background(), fixture.id, a.ID, a.RepoObject(), randomID("claim"), "start_task"); err != nil {
					t.Fatalf("released authorization cannot be claimed again: %v", err)
				}
			}
		})
	}
}

func Test0152P2ReleaseWhitelistEntries(t *testing.T) {
	for _, code := range []string{"DEVICE_OFFLINE", "PROTOCOL_UNSUPPORTED", "EXECUTION_POLICY_UNENFORCEABLE", "UNAUTHORIZED", "RECURSION_DENIED", "OVERLOADED"} {
		t.Run(code, func(t *testing.T) {
			fixture := newPolicyFixture(t, "full")
			now := fixture.clock.Now()
			a := approvedRepoAuthorization(t, fixture.module.store, &now, randomID("auth"))
			fixture.bridge.bootstrapCode = code
			if result := fixture.startMerge(a.ID); result.Code != code {
				t.Fatalf("result=%+v", result)
			}
			stored, err := fixture.module.store.Authorization(context.Background(), fixture.id, a.ID)
			if err != nil || stored.Status != "approved" {
				t.Fatalf("release code %s left status=%s err=%v", code, stored.Status, err)
			}
		})
	}
}

func Test0152P2ExpiryBoundaryFakeClock(t *testing.T) {
	t.Run("claim", func(t *testing.T) {
		fixture := newPolicyFixture(t, "ask")
		now := fixture.clock.Now()
		auth := approvedRepoAuthorization(t, fixture.module.store, &now, "claim-boundary")
		fixture.module.wakeMu.Lock()
		defer fixture.module.wakeMu.Unlock()
		fixture.clock.advance(auth.ExpiresAt.Add(-time.Millisecond))
		if err := fixture.module.store.ClaimAuthorization(context.Background(), fixture.id, auth.ID, auth.RepoObject(), "claim-before", "start_task"); err != nil {
			t.Fatalf("1ms before expiry claim=%v", err)
		}
		if err := fixture.module.store.ReleaseAuthorization(context.Background(), fixture.id, auth.ID, "claim-before", fixture.clock.Now()); err != nil {
			t.Fatal(err)
		}
		fixture.clock.advance(auth.ExpiresAt)
		if err := fixture.module.store.ClaimAuthorization(context.Background(), fixture.id, auth.ID, auth.RepoObject(), "claim-equal", "start_task"); !errors.Is(err, ErrAuthorizationExpired) {
			t.Fatalf("equal expiry claim=%v", err)
		}
	})
	for _, offset := range []time.Duration{-time.Millisecond, 0} {
		t.Run(fmt.Sprint(offset), func(t *testing.T) {
			fixture := newPolicyFixture(t, "ask")
			id := fixture.pendingDecision(t, "request_authorization:deploy")
			auth, _ := fixture.module.store.Authorization(context.Background(), fixture.id, id)
			fixture.clock.advance(auth.ExpiresAt.Add(offset))
			err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"}))
			if offset < 0 {
				stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, id)
				if err != nil || stored.Status != "approved" || stored.ExpiresAtMS != fixture.clock.Now().Add(authorizationUseTTL).UnixMilli() {
					t.Fatalf("1ms before expiry approve err=%v status=%s", err, stored.Status)
				}
			} else {
				if err == nil || err.Error() != "AUTHORIZATION_EXPIRED" || fixture.wakeCount(t, "expired") != 1 {
					t.Fatalf("equal expiry approval=%v", err)
				}
				stored, readErr := fixture.module.store.Authorization(context.Background(), fixture.id, id)
				if readErr != nil || stored.Status != "expired" || stored.Decision != "expired" {
					t.Fatalf("expiry was not persisted: authorization=%+v err=%v", stored, readErr)
				}
				var cardState string
				if readErr := fixture.module.store.db.QueryRow(`SELECT json_extract(card_json,'$.cardState') FROM conversation_messages WHERE id=?`, "authorization-card:"+id).Scan(&cardState); readErr != nil || cardState != "expired" {
					t.Fatalf("expiry card was not finalized: state=%q err=%v", cardState, readErr)
				}
				if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err == nil || err.Error() != "AUTHORIZATION_EXPIRED" {
					t.Fatalf("already expired approval=%v", err)
				}
			}
		})
	}
}

func Test0152P2RevokeBetweenIssueAndUse(t *testing.T) {
	store, ctx := newAuthorizationFixture(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a := approvedRepoAuthorization(t, store, &now, "auth-revoked")
	if err := store.RevokeAuthorizationRule(ctx, "assistant-a", "rule-a"); err != nil {
		t.Fatal(err)
	}
	stored, _ := store.Authorization(ctx, "assistant-a", a.ID)
	if stored.Status != "expired" {
		t.Fatalf("revoked authorization=%+v", stored)
	}
	if err := store.ClaimAuthorization(ctx, "assistant-a", a.ID, RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: 27, HeadSHA: fixtureSHA}, "claim-revoked", "start_task"); !errors.Is(err, ErrAuthorizationRevoked) {
		t.Fatalf("revoked claim=%v", err)
	}
	for range 16 {
		b := approvedRepoAuthorization(t, store, &now, randomID("auth"))
		var wg sync.WaitGroup
		var claimErr, revokeErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			claimErr = store.ClaimAuthorization(ctx, "assistant-a", b.ID, b.RepoObject(), randomID("claim"), "start_task")
		}()
		go func() {
			defer wg.Done()
			<-start
			revokeErr = store.RevokeAuthorizationRule(ctx, "assistant-a", "rule-a")
		}()
		close(start)
		wg.Wait()
		if revokeErr != nil {
			t.Fatalf("revoke failed: %v", revokeErr)
		}
		stored, err := store.Authorization(ctx, "assistant-a", b.ID)
		if err != nil {
			t.Fatal(err)
		}
		if claimErr == nil {
			if stored.Status != "used" || stored.ClaimToken == "" {
				t.Fatal("claim won but the authorization was not used")
			}
		} else if !errors.Is(claimErr, ErrAuthorizationRevoked) || stored.Status != "expired" || stored.ClaimToken != "" {
			t.Fatalf("revoke won: status=%s err=%v", stored.Status, claimErr)
		}
	}
}

func Test0152P2ReleaseOwnTokenOnly(t *testing.T) {
	store, ctx := newAuthorizationFixture(t)
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a := approvedRepoAuthorization(t, store, &now, "auth-token")
	if err := store.ClaimAuthorization(ctx, "assistant-a", a.ID, RepoObject{ActionType: a.ActionType, Repo: a.Repo, PullRequest: 27, HeadSHA: fixtureSHA}, "claim-owner", "start_task"); err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseAuthorization(ctx, "assistant-a", a.ID, "claim-other", now); !errors.Is(err, ErrAuthorizationConsumed) {
		t.Fatalf("foreign token release=%v", err)
	}
	if err := store.ReleaseAuthorization(ctx, "assistant-a", a.ID, "claim-owner", now); err != nil {
		t.Fatal(err)
	}
}
