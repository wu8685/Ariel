package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFakeGitForwardsReadOnlyArgumentsAndExitStatus(t *testing.T) {
	for _, exitCode := range []int{0, 23} {
		t.Run(fmt.Sprintf("exit_%d", exitCode), func(t *testing.T) {
			root := t.TempDir()
			wrapper := filepath.Join(root, "wrapper")
			real := filepath.Join(root, "real")
			workspace := filepath.Join(root, "workspace with spaces")
			for _, directory := range []string{wrapper, real, workspace} {
				if err := os.Mkdir(directory, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			fakeGit := filepath.Join(wrapper, "git")
			if err := os.Symlink(executable, fakeGit); err != nil {
				t.Fatal(err)
			}
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\000' \"$@\" > \"$P2_PASSTHROUGH_CAPTURE\"\nexit %d\n", exitCode)
			if err := os.WriteFile(filepath.Join(real, "git"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			capture := filepath.Join(root, "forwarded-argv")
			ledger := filepath.Join(root, "ledger.jsonl")
			args := []string{"-C", workspace, "status", "--short"}
			command := commandForHelper(t, fakeGit, args...)
			command.Dir = workspace
			command.Env = []string{"PUCK_FAKE_GH_HELPER=1", "PUCK_E2E_REPO_LEDGER=" + ledger, "P2_PASSTHROUGH_CAPTURE=" + capture, "PATH=" + wrapper + string(filepath.ListSeparator) + real}
			runErr := command.Run()
			actualExit := 0
			if runErr != nil {
				failed, ok := runErr.(*exec.ExitError)
				if !ok {
					t.Fatal("wrapper did not start")
				}
				actualExit = failed.ExitCode()
			}
			if actualExit != exitCode {
				t.Fatalf("read-only command exit=%d want=%d", actualExit, exitCode)
			}
			forwarded, err := os.ReadFile(capture)
			if err != nil || string(forwarded) != strings.Join(args, "\x00")+"\x00" {
				t.Fatal("read-only git did not receive the complete unchanged argv")
			}
			canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
			if err != nil {
				t.Fatal("fixture workspace could not be resolved")
			}
			body, err := os.ReadFile(ledger)
			var entry ledgerEntry
			if err != nil || json.Unmarshal(body, &entry) != nil || !reflect.DeepEqual(entry.Argv, append([]string{"git"}, args...)) || entry.CWD != canonicalWorkspace {
				t.Fatal("read-only command was not recorded before passthrough")
			}
		})
	}
}

func TestRealGitLookupSkipsUnusableCandidates(t *testing.T) {
	for _, kind := range []string{"directory", "non_executable"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			invalid := filepath.Join(root, "invalid")
			real := filepath.Join(root, "real")
			for _, directory := range []string{invalid, real} {
				if err := os.Mkdir(directory, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "directory" {
				if err := os.Mkdir(filepath.Join(invalid, "git"), 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(filepath.Join(invalid, "git"), []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			expected := filepath.Join(real, "git")
			if err := os.WriteFile(expected, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", invalid+string(filepath.ListSeparator)+real)
			actual, err := realGit()
			if err != nil || actual != expected {
				t.Fatal("real git lookup selected an unusable candidate")
			}
		})
	}
}

func TestFakeGHRequiresWritableLedgerBeforeExecution(t *testing.T) {
	for _, kind := range []string{"missing", "directory"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			fakeGH := filepath.Join(root, "gh")
			if err := os.Symlink(executable, fakeGH); err != nil {
				t.Fatal(err)
			}
			ledger := ""
			if kind == "directory" {
				ledger = root
			}
			command := commandForHelper(t, fakeGH, "pr", "merge", "27", "-R", "owner/repo")
			command.Env = []string{"PUCK_FAKE_GH_HELPER=1", "PUCK_E2E_REPO_LEDGER=" + ledger}
			failed, ok := command.Run().(*exec.ExitError)
			if !ok || failed.ExitCode() != 70 {
				t.Fatal("gh wrapper continued without a writable ledger")
			}
		})
	}
}
