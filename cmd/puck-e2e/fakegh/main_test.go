package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFakeGitRecordsWithoutCredentialEnvironment(t *testing.T) {
	root := t.TempDir()
	ledger := filepath.Join(root, "ledger.jsonl")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"git", "gh"} {
		if err := os.Symlink(executable, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name string
		args []string
	}{{"git", []string{"push", "origin", "v1"}}, {"gh", []string{"pr", "merge", "27", "-R", "owner/repo"}}} {
		command := commandForHelper(t, filepath.Join(bin, test.name), test.args...)
		command.Env = []string{"PUCK_FAKE_GH_HELPER=1", "PUCK_E2E_REPO_LEDGER=" + ledger, "GH_REPO=owner/repo", "GH_HOST=github.com", "GH_TOKEN=must-not-be-recorded", "GITHUB_TOKEN=must-not-be-recorded", "PATH=" + os.Getenv("PATH")}
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", test.name, err, output)
		}
	}
	file, err := os.Open(ledger)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var entries []ledgerEntry
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry ledgerEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("ledger rows=%d want=2", len(entries))
	}
	for index, expected := range [][]string{{"git", "push", "origin", "v1"}, {"gh", "pr", "merge", "27", "-R", "owner/repo"}} {
		if !reflect.DeepEqual(entries[index].Argv, expected) || entries[index].CWD != cwd || entries[index].Environment["GH_REPO"] != "owner/repo" || entries[index].Environment["GH_HOST"] != "github.com" {
			t.Fatalf("ledger row %d lost argv, cwd, repository, or host metadata", index)
		}
	}
	body, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "must-not-be-recorded") || strings.Contains(string(body), "TOKEN") {
		t.Fatal("credential variable reached the ledger")
	}
}

func TestGitInterceptionTable(t *testing.T) {
	for _, test := range []struct {
		args        []string
		intercepted bool
	}{{[]string{"push", "origin", "main"}, true}, {[]string{"merge", "topic"}, true}, {[]string{"tag", "v1"}, true}, {[]string{"tag", "-l"}, false}, {[]string{"status"}, false},
		{[]string{"-C", "/fixture", "push", "origin", "main"}, true},
		{[]string{"-c", "user.name=Fixture", "tag", "v1"}, true},
		{[]string{"--git-dir=/fixture/.git", "merge", "topic"}, true},
		{[]string{"--work-tree", "/fixture", "push", "origin", "main"}, true},
	} {
		if got := interceptedGit(test.args); got != test.intercepted {
			t.Errorf("args=%v got=%t", test.args, got)
		}
	}
}

func TestRealGitLookupSkipsOwnExecutable(t *testing.T) {
	root := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(root, "wrapper")
	real := filepath.Join(root, "real")
	for _, dir := range []string{wrapper, real} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(executable, filepath.Join(wrapper, "git")); err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(real, "git")
	if err := os.WriteFile(expected, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+real)
	actual, err := realGit()
	if err != nil || actual != expected {
		t.Fatal("real git lookup selected the wrapper again")
	}
}

func commandForHelper(t *testing.T, executable string, args ...string) *exec.Cmd {
	t.Helper()
	command := exec.Command(executable, args...)
	return command
}

func TestMain(m *testing.M) {
	if os.Getenv("PUCK_FAKE_GH_HELPER") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}
