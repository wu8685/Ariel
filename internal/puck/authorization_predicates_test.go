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
