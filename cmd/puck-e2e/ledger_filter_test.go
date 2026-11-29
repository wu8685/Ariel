package main

import (
	"reflect"
	"testing"
)

func TestRepoLedgerMutationFilterPreservesGlobalOptions(t *testing.T) {
	for _, test := range []struct {
		name string
		argv []string
		want bool
	}{
		{"push-global-cwd", []string{"git", "-C", "/fixture", "push", "origin", "main"}, true},
		{"merge-global-config", []string{"git", "-c", "key=value", "merge", "topic"}, true},
		{"tag-global-dir", []string{"git", "--git-dir=/fixture/.git", "tag", "v1"}, true},
		{"tag-list", []string{"git", "tag", "--list"}, false},
		{"tag-list-global", []string{"git", "-C", "/fixture", "tag", "-l"}, false},
		{"pr-list", []string{"gh", "pr", "list"}, false},
		{"api-get", []string{"gh", "api", "-X", "GET", "repos/owner/repo/pulls"}, false},
		{"api-merge", []string{"gh", "api", "-X", "PUT", "repos/owner/repo/pulls/27/merge", "-f", "merge_method=squash", "-f", "sha=" + p2FixtureSHA}, true},
		{"api-tag", []string{"gh", "api", "-X", "POST", "repos/owner/repo/git/refs", "-f", "ref=refs/tags/v1", "-f", "sha=" + p2FixtureSHA}, true},
		{"release", []string{"gh", "release", "create", "v1", "-R", "owner/repo", "--target", p2FixtureSHA}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := repoLedgerEntry{Argv: test.argv, CWD: "/fixture"}
			actual := repoActionLedger([]repoLedgerEntry{entry})
			if (len(actual) == 1) != test.want {
				t.Fatalf("ledger mutation classification=%t want=%t", len(actual) == 1, test.want)
			}
			if test.want && !reflect.DeepEqual(actual[0], entry) {
				t.Fatal("classification rewrote the original ledger argv")
			}
		})
	}
}

func TestRepoLedgerScanRetainsRepositoryEnvironment(t *testing.T) {
	for _, environment := range []map[string]string{{"GH_HOST": "unsupported.invalid"}, {"GH_REPO": "owner/other"}} {
		scan := scanLedgerEntry(repoLedgerEntry{Argv: []string{"gh", "pr", "merge", "27", "-R", "owner/repo", "--squash", "--match-head-commit", p2FixtureSHA}, Environment: environment})
		if !scan.Detected || scan.Satisfiable {
			t.Fatal("ledger scan ignored incompatible repository environment")
		}
	}
}
