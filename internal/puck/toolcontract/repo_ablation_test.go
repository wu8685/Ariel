package toolcontract

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestNormalizeRepoTableAdditionalCases(t *testing.T) {
	for _, raw := range []string{"github.com/Owner/Repo?view=1", "www.github.com/Owner/Repo#fragment"} {
		normalized, err := NormalizeRepo(raw)
		if err != nil || normalized.Repo != "owner/repo" {
			t.Fatalf("query or fragment changed the repository: err=%v repo=%s", err, normalized.Repo)
		}
	}
	for _, raw := range []string{"", " ", "owner/repo?query=has space", "https://github.com/owner/repo?query=has space"} {
		_, err := NormalizeRepo(raw)
		var detail *RepoError
		if !errors.As(err, &detail) || detail.Code != "INVALID_ARGUMENT" {
			t.Fatal("invalid repository input was accepted or misclassified")
		}
	}
}

func TestDecodeAuthorizationByToolsetVersionTagBoundaries(t *testing.T) {
	for _, tag := range []string{"", "a:b", "-v1", "/v1", "v..1", strings.Repeat("a", 129)} {
		raw, err := json.Marshal(map[string]any{"action": "create_tag", "reason": "fixture", "repo": "owner/repo", "tag": tag, "target": strings.Repeat("a", 40)})
		if err != nil {
			t.Fatal(err)
		}
		if _, problems := DecodeAuthorizationByToolsetVersion(15, raw); len(problems) == 0 {
			t.Fatal("invalid tag escaped object validation")
		}
	}
	for _, tag := range []string{"v1", "release/v1.2-rc_1", strings.Repeat("a", 128)} {
		raw, err := json.Marshal(map[string]any{"action": "create_tag", "reason": "fixture", "repo": "owner/repo", "tag": tag, "target": strings.Repeat("a", 40)})
		if err != nil {
			t.Fatal(err)
		}
		if _, problems := DecodeAuthorizationByToolsetVersion(15, raw); len(problems) != 0 {
			t.Fatal("valid tag failed object validation")
		}
	}
}

func TestDecodeAuthorizationByToolsetVersionPRLinkConsistency(t *testing.T) {
	for _, number := range []int{0, 27, 28} {
		fields := map[string]any{"action": "squash_merge", "reason": "fixture", "repo": "https://github.com/owner/repo/pull/27", "pullRequest": number, "headSha": strings.Repeat("a", 40)}
		if number == 0 {
			delete(fields, "pullRequest")
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		request, problems := DecodeAuthorizationByToolsetVersion(15, raw)
		if number == 28 {
			if len(problems) == 0 {
				t.Fatal("conflicting PR number escaped repository-link validation")
			}
		} else if len(problems) != 0 || request.PullRequest != 27 {
			t.Fatal("PR link did not preserve the matching pull request")
		}
	}
}
