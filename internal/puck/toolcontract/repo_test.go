package toolcontract

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestNormalizeRepoTable(t *testing.T) {
	valid := map[string]string{
		"Owner/Repo":                                  "owner/repo",
		"github.com/Owner/Repo":                       "owner/repo",
		"https://github.com/Owner/Repo.git/":          "owner/repo",
		"https://www.github.com/Owner/Repo?x=1":       "owner/repo",
		"git@github.com:Owner/Repo.git":               "owner/repo",
		"ssh://git@github.com/Owner/Repo.git":         "owner/repo",
		"https://github.com/Owner/Repo/pull/27":       "owner/repo",
		"https://github.com/Owner/Repo/pull/27/files": "owner/repo",
	}
	for input, want := range valid {
		t.Run(input, func(t *testing.T) {
			got, err := NormalizeRepo(input)
			if err != nil || got.Repo != want {
				t.Fatalf("NormalizeRepo(%q)=%+v, %v; want %q", input, got, err, want)
			}
		})
	}
	pr, err := NormalizeRepo("https://github.com/Owner/Repo/pull/27/files")
	if err != nil || pr.PullRequest != 27 {
		t.Fatalf("PR reference=%+v err=%v", pr, err)
	}
	for _, input := range []string{
		"https://github.example.com/o/n", "https://user:pass@github.com/o/n", "https://git@github.com/o/n",
		"http://github.com/o/n", "fork-owner:branch", "o/n/extra", "-owner/n", "o/..", "o/a..b", "o/n:main",
	} {
		t.Run("reject_"+input, func(t *testing.T) {
			if _, err := NormalizeRepo(input); err == nil {
				t.Fatalf("NormalizeRepo(%q) unexpectedly succeeded", input)
			}
		})
	}
	var repoErr *RepoError
	if _, err := NormalizeRepo("https://github.example.com/o/n"); !errors.As(err, &repoErr) || repoErr.Code != "REPO_HOST_UNSUPPORTED" {
		t.Fatalf("GHE error=%v", err)
	}
	for _, input := range []string{"git@git.example.com:owner/repo.git", "git.example.com/owner/repo"} {
		if _, err := NormalizeRepo(input); !errors.As(err, &repoErr) || repoErr.Code != "REPO_HOST_UNSUPPORTED" {
			t.Fatalf("unsupported host was not classified: err=%v", err)
		}
	}
	for _, input := range []string{
		"https://github.com/owner/repo/pull/27/files", "https://github.com/owner/repo?x=1",
		"owner/repo/", "https://github.com/owner/repo.git/",
	} {
		t.Run("roundtrip_"+input, func(t *testing.T) {
			reference, err := NormalizeRepo(input)
			if err != nil || reference.PullRequest != 0 && reference.PullRequest != 27 {
				t.Fatalf("NormalizeRepo(%q)=%+v, %v", input, reference, err)
			}
			if again, err := NormalizeRepo(reference.Repo); err != nil || again.Repo != reference.Repo {
				t.Fatalf("normalized repo is not stable: %+v, %v", again, err)
			}
		})
	}
	for _, input := range []string{
		"https://github.com/owner/repo.git/files",
	} {
		t.Run("unsupported_"+input, func(t *testing.T) {
			if _, err := NormalizeRepo(input); err == nil {
				t.Fatal("unsupported repository path unexpectedly succeeded")
			}
		})
	}
}

func TestDecodeAuthorizationByToolsetVersion(t *testing.T) {
	raw := json.RawMessage(`{"action":"squash_merge","reason":"fixture","repo":"Owner/Repo","pullRequest":27,"headSha":"0123456789abcdef0123456789abcdef01234567"}`)
	legacy, details := DecodeAuthorizationByToolsetVersion(14, raw)
	if len(details) == 0 || legacy.Repo != "" {
		t.Fatalf("toolset 14 accepted new fields: %+v %+v", legacy, details)
	}
	current, details := DecodeAuthorizationByToolsetVersion(15, raw)
	if len(details) != 0 || current.Repo != "Owner/Repo" || current.PullRequest != 27 {
		t.Fatalf("toolset 15 decode=%+v %+v", current, details)
	}
	for _, input := range []string{
		`{"action":"squash_merge","reason":"x","repo":"o/n","headSha":"0123456789abcdef0123456789abcdef01234567"}`,
		`{"action":"squash_merge","reason":"x","repo":"o/n","pullRequest":27,"headSha":"short"}`,
		`{"action":"create_tag","reason":"x","repo":"o/n","tag":"v1"}`,
		`{"action":"create_tag","reason":"x","repo":"o/n","tag":"v1","target":"branch"}`,
	} {
		if _, details := DecodeAuthorizationByToolsetVersion(Version, json.RawMessage(input)); len(details) == 0 {
			t.Fatalf("invalid object accepted: %s", input)
		}
	}
	if Version != 15 {
		t.Fatalf("Version=%d want 15", Version)
	}
	definition, ok := DefinitionFor(Version, "request_authorization")
	if !ok || !strings.Contains(definition.Description, "Full Access") {
		t.Fatal("toolset 15 request_authorization description is missing the repository invariant")
	}
	for _, name := range []string{"start_task", "send_turn"} {
		definition, _ := DefinitionFor(Version, name)
		if _, ok := definition.InputSchema["properties"].(map[string]any)["repoAuthorization"]; !ok {
			t.Fatalf("%s schema lacks repoAuthorization", name)
		}
	}
	if _, details := DecodeStartTaskByToolsetVersion(14, json.RawMessage(`{"deviceId":"d","cwd":"/fixture","goal":"g","prompt":"p","repoAuthorization":"auth"}`)); len(details) == 0 {
		t.Fatal("toolset 14 start_task accepted repoAuthorization")
	}
	if input, details := DecodeStartTaskByToolsetVersion(15, json.RawMessage(`{"deviceId":"d","cwd":"/fixture","goal":"g","prompt":"p","repoAuthorization":"auth"}`)); len(details) != 0 || input.RepoAuthorization != "auth" {
		t.Fatalf("toolset 15 start_task decode=%+v %+v", input, details)
	}
	if input, details := DecodeSendTurnByToolsetVersion(15, json.RawMessage(`{"taskId":"task","text":"p","repoAuthorization":"auth"}`)); len(details) != 0 || input.RepoAuthorization != "auth" {
		t.Fatalf("toolset 15 send_turn decode=%+v %+v", input, details)
	}
	if _, details := DecodeSendTurnByToolsetVersion(14, json.RawMessage(`{"taskId":"task","text":"p","repoAuthorization":"auth"}`)); len(details) == 0 {
		t.Fatal("toolset 14 send_turn accepted repoAuthorization")
	}
}
