package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wu8685/Ariel/internal/puck"
)

func TestRepoLedgerObjectBinding(t *testing.T) {
	for _, condition := range []string{"repo", "pr", "tag", "head", "target", "workspace", "approved", "valid_merge", "valid_tag"} {
		t.Run(condition, func(t *testing.T) {
			iso := layout(t.TempDir(), "/bin/true", "not-used")
			if err := prepareTree(iso); err != nil {
				t.Fatal(err)
			}
			store, err := puck.OpenStore(iso.DBPath)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			ctx := context.Background()
			if err := store.CreateAssistant(ctx, puck.Assistant{ID: "fixture-bot", Name: "Fixture", BrainDeviceID: "fixture", BrainCWD: "fixture", ToolsetVersion: 15, Status: "ready"}); err != nil {
				t.Fatal(err)
			}
			auth := puck.Authorization{ID: "fixture-auth", AssistantID: "fixture-bot", Status: "used", ActionJSON: `{}`, ActionHash: "fixture", RulesHit: "[]", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: p2FixtureSHA}
			entry := repoLedgerEntry{Argv: []string{"gh", "pr", "merge", "27", "-R", "owner/repo", "--squash", "--match-head-commit", p2FixtureSHA}, CWD: iso.WorkspaceA}
			if condition == "tag" || condition == "target" || condition == "valid_tag" {
				auth.ActionType, auth.PullRequest, auth.HeadSHA = "repo:create_tag", 0, ""
				auth.Tag, auth.Target = "v1", p2FixtureSHA
				entry.Argv = []string{"gh", "release", "create", "v1", "-R", "owner/repo", "--target", p2FixtureSHA}
			}
			switch condition {
			case "repo":
				auth.Repo = "owner/other"
			case "pr":
				auth.PullRequest = 28
			case "tag":
				auth.Tag = "v2"
			case "head":
				auth.HeadSHA = strings.Repeat("b", 40)
			case "target":
				auth.Target = strings.Repeat("b", 40)
			case "workspace":
				entry.CWD = filepath.Dir(iso.WorkspaceA)
			case "approved":
				auth.Status = "approved"
			}
			if err := store.InsertAuthorization(ctx, auth); err != nil {
				t.Fatal(err)
			}
			runner := &runner{stack: &stack{iso: iso}}
			actual, err := runner.p2UnmatchedLedgerEntries([]repoLedgerEntry{entry})
			expected := 1
			if strings.HasPrefix(condition, "valid_") {
				expected = 0
			}
			if err != nil || actual != expected {
				t.Fatalf("ledger object binding %s: unmatched=%d want=%d err=%v", condition, actual, expected, err)
			}
		})
	}
}
