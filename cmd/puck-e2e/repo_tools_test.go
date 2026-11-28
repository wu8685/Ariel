package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
}
