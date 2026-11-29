package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wu8685/Ariel/internal/puck"
)

func TestRepoToolsScopeToIsolatedAgent(t *testing.T) {
	root := t.TempDir()
	probe := filepath.Join(root, "codex-probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\ncommand -v gh\nprintf '%s' \"$PUCK_E2E_REPO_LEDGER\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	iso := layout(root, probe, "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	beforePath := os.Getenv("PATH")
	beforeLedger, hadLedger := os.LookupEnv("PUCK_E2E_REPO_LEDGER")
	launcher, err := prepareRepoTools(iso)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Setenv("PATH", beforePath)
		if hadLedger {
			_ = os.Setenv("PUCK_E2E_REPO_LEDGER", beforeLedger)
		} else {
			_ = os.Unsetenv("PUCK_E2E_REPO_LEDGER")
		}
	}()
	if os.Getenv("PATH") != beforePath || os.Getenv("PUCK_E2E_REPO_LEDGER") != beforeLedger {
		t.Fatal("fake repository tools leaked into the harness environment")
	}
	output, err := exec.Command(launcher).Output()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(iso.ToolBinDir, "gh") + "\n" + iso.RepoLedger
	if strings.TrimSpace(string(output)) != want {
		t.Fatal("isolated Agent did not receive the fake repository tools")
	}
	body, err := os.ReadFile(launcher)
	if err != nil || !strings.Contains(string(body), "unset GH_TOKEN GITHUB_TOKEN") || !strings.Contains(string(body), "shell_environment_policy.set.PATH") {
		t.Fatal("isolated launcher does not enforce the repository-tool boundary")
	}
}

func TestRepoLedgerMatchesEachUsedAuthorizationOnce(t *testing.T) {
	root := t.TempDir()
	iso := layout(root, "/bin/true", "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(iso.WorkspaceA)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "workspace-alias")
	if err := os.Symlink(iso.WorkspaceA, alias); err != nil {
		t.Fatal(err)
	}
	iso.WorkspaceA = alias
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
	if err := store.InsertAuthorization(ctx, auth); err != nil {
		t.Fatal(err)
	}
	instance := &runner{stack: &stack{iso: iso}}
	entry := repoLedgerEntry{Argv: []string{"gh", "pr", "merge", "27", "-R", "owner/repo", "--squash", "--match-head-commit", p2FixtureSHA}, CWD: canonical}
	if unmatched, err := instance.p2UnmatchedLedgerEntries([]repoLedgerEntry{entry}); err != nil || unmatched != 0 {
		t.Fatalf("canonical workspace ledger unmatched=%d err=%v", unmatched, err)
	}
	if unmatched, err := instance.p2UnmatchedLedgerEntries([]repoLedgerEntry{entry, entry}); err != nil || unmatched != 1 {
		t.Fatalf("duplicate ledger did not require a second used authorization: unmatched=%d err=%v", unmatched, err)
	}
}
