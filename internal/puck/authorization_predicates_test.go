package puck

import (
	"strings"
	"testing"
	"time"
)

func Test0152P2ClaimPredicatesIndependently(t *testing.T) {
	for _, condition := range []string{"id", "assistant", "pending", "rejected", "used", "used_receipt", "expiry", "action", "repo", "pull_request", "tag", "head_sha", "target", "rule"} {
		t.Run(condition, func(t *testing.T) {
			store, ctx := newAuthorizationFixture(t)
			now := store.now()
			auth := approvedRepoAuthorization(t, store, &now, "auth-predicate")
			object := auth.RepoObject()
			assistantID, authorizationID := auth.AssistantID, auth.ID
			switch condition {
			case "id":
				authorizationID = "absent-authorization"
			case "assistant":
				assistantID = "assistant-b"
			case "pending", "rejected", "used":
				if _, err := store.db.ExecContext(ctx, `UPDATE authorizations SET status=? WHERE id=?`, condition, auth.ID); err != nil {
					t.Fatal(err)
				}
			case "used_receipt":
				if _, err := store.db.ExecContext(ctx, `UPDATE authorizations SET used_at=?,used_at_ms=? WHERE id=?`, nowText(now), now.UnixMilli(), auth.ID); err != nil {
					t.Fatal(err)
				}
			case "expiry":
				store.now = func() time.Time { return auth.ExpiresAt }
			case "action":
				object.ActionType = "repo:create_tag"
			case "repo":
				object.Repo = "owner/other"
			case "pull_request":
				object.PullRequest++
			case "tag":
				object.Tag = "v-other"
			case "head_sha":
				object.HeadSHA = strings.Repeat("a", 40)
			case "target":
				object.Target = strings.Repeat("b", 40)
			case "rule":
				if _, err := store.db.ExecContext(ctx, `DELETE FROM authorization_rules WHERE id=?`, auth.RuleID); err != nil {
					t.Fatal(err)
				}
			}
			before, err := store.Authorization(ctx, auth.AssistantID, auth.ID)
			if err != nil {
				t.Fatal(err)
			}
			err = store.ClaimAuthorization(ctx, assistantID, authorizationID, object, "claim-invalid", "send_turn")
			if err == nil {
				t.Fatalf("claim accepted with invalid %s", condition)
			}
			after, err := store.Authorization(ctx, auth.AssistantID, auth.ID)
			if err != nil {
				t.Fatal(err)
			}
			if before.Status != after.Status || before.ClaimToken != after.ClaimToken || before.ClaimedTool != after.ClaimedTool {
				t.Fatalf("rejected claim changed authorization for %s", condition)
			}
		})
	}
}

func Test0152P2ReleasePredicatesIndependently(t *testing.T) {
	for _, condition := range []string{"id", "assistant", "status", "claim_token", "expiry", "rule", "own_claim"} {
		t.Run(condition, func(t *testing.T) {
			store, ctx := newAuthorizationFixture(t)
			now := store.now()
			auth := approvedRepoAuthorization(t, store, &now, "auth-release-predicate")
			if err := store.ClaimAuthorization(ctx, auth.AssistantID, auth.ID, auth.RepoObject(), "own-claim", "send_turn"); err != nil {
				t.Fatal(err)
			}
			assistantID, authorizationID, token := auth.AssistantID, auth.ID, "own-claim"
			expectedStatus := "used"
			allowed := false
			switch condition {
			case "id":
				authorizationID = "absent-authorization"
			case "assistant":
				assistantID = "assistant-b"
			case "status":
				expectedStatus = "approved"
				if _, err := store.db.ExecContext(ctx, `UPDATE authorizations SET status='approved' WHERE id=?`, auth.ID); err != nil {
					t.Fatal(err)
				}
			case "claim_token":
				token = "other-claim"
			case "expiry":
				now = auth.ExpiresAt
				allowed, expectedStatus = true, "expired"
			case "rule":
				if _, err := store.db.ExecContext(ctx, `DELETE FROM authorization_rules WHERE id=?`, auth.RuleID); err != nil {
					t.Fatal(err)
				}
				allowed, expectedStatus = true, "expired"
			case "own_claim":
				allowed, expectedStatus = true, "approved"
			}
			err := store.ReleaseAuthorization(ctx, assistantID, authorizationID, token, now)
			if (err == nil) != allowed {
				t.Fatalf("release result for %s: err=%v allowed=%t", condition, err, allowed)
			}
			stored, err := store.Authorization(ctx, auth.AssistantID, auth.ID)
			if err != nil || stored.Status != expectedStatus || stored.ExpiresAtMS != auth.ExpiresAtMS {
				t.Fatalf("release changed state or deadline incorrectly for %s: err=%v", condition, err)
			}
			if allowed {
				if stored.ClaimToken != "" || stored.ClaimedTool != "" || stored.UsedAt != nil || stored.UsedAtMS != nil {
					t.Fatal("released claim retained use receipt")
				}
			} else if stored.ClaimToken != "own-claim" || stored.ClaimedTool != "send_turn" || stored.UsedAt == nil || stored.UsedAtMS == nil {
				t.Fatal("rejected release altered the owner's claim")
			}
		})
	}
}
