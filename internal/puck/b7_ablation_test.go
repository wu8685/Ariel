package puck

import (
	"reflect"
	"strings"
	"testing"
)

func TestB7SubstitutionInCompoundCommandRequiresCard(t *testing.T) {
	prompt := "printf '%s' $(echo fixture) suffix; gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA
	scan := ScanB7Prompt(prompt)
	if !scan.Detected || scan.Satisfiable {
		t.Fatalf("a compound command with expansion must require a B7 card: detected=%t satisfiable=%t", scan.Detected, scan.Satisfiable)
	}
}

func TestB7IndependentParserGuards(t *testing.T) {
	for _, test := range []struct {
		name   string
		prompt string
	}{
		{"quoted_variable", `gh pr merge 27 -R owner/repo --squash --match-head-commit ` + fixtureSHA + ` --body "$MERGE_BODY"`},
		{"duplicate_head", "gh pr merge 27 -R owner/repo --squash --match-head-commit " + fixtureSHA + " --match-head-commit " + strings.Repeat("a", 40)},
		{"missing_strategy", "gh pr merge 27 -R owner/repo --match-head-commit " + fixtureSHA},
		{"merge_conflicts_with_squash", "gh pr merge 27 -R owner/repo --squash --merge --match-head-commit " + fixtureSHA},
		{"rebase_conflicts_with_squash", "gh pr merge 27 -R owner/repo --squash --rebase --match-head-commit " + fixtureSHA},
		{"release_target_branch", "gh release create v1 -R owner/repo --target main"},
		{"rest_merge_strategy", "gh api -X PUT repos/owner/repo/pulls/27/merge -f merge_method=merge -f sha=" + fixtureSHA},
	} {
		t.Run(test.name, func(t *testing.T) {
			scan := ScanB7Prompt(test.prompt)
			if !scan.Detected || scan.Satisfiable {
				t.Fatalf("unsupported command escaped the B7 card: detected=%t satisfiable=%t", scan.Detected, scan.Satisfiable)
			}
		})
	}
	t.Run("hostname_in_merge_parser", func(t *testing.T) {
		scan := parseB7GH([]string{"gh", "pr", "merge", "27", "-R", "owner/repo", "--squash", "--match-head-commit", fixtureSHA, "--hostname", "github.com"}, nil)
		if !scan.Detected || scan.Satisfiable {
			t.Fatal("the merge parser accepted an explicit hostname")
		}
	})
	t.Run("dynamic_argument_in_command_parser", func(t *testing.T) {
		var command []shellToken
		for _, word := range []string{"gh", "pr", "merge", "27", "-R", "owner/repo", "--squash", "--match-head-commit", fixtureSHA, "--body"} {
			command = append(command, shellToken{text: word})
		}
		command = append(command, shellToken{text: "$MERGE_BODY", variable: true})
		scan := parseB7Command(command)
		if !scan.Detected || scan.Satisfiable || scan.Repo != "" {
			t.Fatal("the command parser treated a dynamic argument as a bound repository command")
		}
	})
	for _, mutation := range []string{"mergePullRequest", "enablePullRequestAutoMerge", "mergeBranch"} {
		t.Run(mutation, func(t *testing.T) {
			scan := ScanB7Prompt("gh api graphql -f query='mutation { " + mutation + "(input:{}) { clientMutationId } }'")
			if !scan.Detected || scan.Satisfiable || scan.Family != "squash_merge" {
				t.Fatalf("GraphQL mutation escaped the merge card: detected=%t satisfiable=%t family=%s", scan.Detected, scan.Satisfiable, scan.Family)
			}
		})
	}
	for _, prompt := range []string{
		"git tag stable",
		"git tag v0.3.0",
		"git push origin v0.3.0",
		"git push origin refs/tags/v0.3.0",
		"git push --tags origin",
		"git push --follow-tags origin",
		"gh api -X POST repos/owner/repo/git/tags -f tag=v1 -f object=" + fixtureSHA,
		"gh api -X POST repos/owner/repo/releases -f tag_name=v1",
		"gh api -X POST repos/owner/repo/git/tags",
		"gh api -X POST repos/owner/repo/releases",
	} {
		t.Run(prompt, func(t *testing.T) {
			scan := ScanB7Prompt(prompt)
			if !scan.Detected || scan.Satisfiable || scan.Family != "create_tag" {
				t.Fatalf("tag command lost its action family: detected=%t satisfiable=%t family=%s", scan.Detected, scan.Satisfiable, scan.Family)
			}
		})
	}
}

func TestB7CommandPrefixAndGlobalOptions(t *testing.T) {
	for _, prefix := range [][]string{
		{"command", "--"},
		{"env", "-u", "UNUSED_FIXTURE"},
		{"sudo", "-n"},
	} {
		t.Run(prefix[0], func(t *testing.T) {
			command := []string{"git", "push", "origin", "main"}
			got, executable, dynamic, ok := stripB7CommandPrefix(append(prefix, command...))
			if !ok || dynamic || executable != "git" || !reflect.DeepEqual(got, command) {
				t.Fatal("command prefix prevented parsing the executable and its arguments")
			}
		})
	}
	for _, option := range []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env"} {
		t.Run(option, func(t *testing.T) {
			got, ok := stripB7GitGlobalOptions([]string{"git", option, "fixture", "push", "origin", "main"})
			if !ok || !reflect.DeepEqual(got, []string{"git", "push", "origin", "main"}) {
				t.Fatal("a global option hid the git subcommand")
			}
		})
	}
}
