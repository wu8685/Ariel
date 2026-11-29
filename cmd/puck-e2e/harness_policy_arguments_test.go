package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestHarnessLauncherAppliesCommandPolicyArguments(t *testing.T) {
	root := t.TempDir()
	probe := filepath.Join(root, "codex-probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	iso := layout(filepath.Join(root, "state with ' quote"), probe, "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	launcher, err := prepareRepoTools(iso)
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(launcher, "app-server").Output()
	if err != nil {
		t.Fatal("launcher did not invoke the isolated model probe")
	}
	args := strings.Split(strings.TrimSpace(string(output)), "\n")
	policy := map[string]string{}
	for index := 1; index < len(args); index += 2 {
		if args[index] != "-c" || index+1 >= len(args) {
			t.Fatal("launcher changed config argument boundaries")
		}
		key, value, found := strings.Cut(args[index+1], "=")
		if !found {
			t.Fatal("launcher emitted an invalid config assignment")
		}
		policy[key] = value
	}
	expected := map[string]string{
		"PATH": iso.ToolBinDir + ":/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME": iso.Root, "CODEX_HOME": iso.Root,
		"GH_CONFIG_DIR": filepath.Join(iso.Root, "empty-gh-config"),
		"GH_TOKEN":      "", "GITHUB_TOKEN": "", "ZDOTDIR": filepath.Join(iso.Root, "zdot"),
		"PUCK_E2E_REPO_LEDGER": iso.RepoLedger,
	}
	for key, value := range expected {
		if actual, exists := policy["shell_environment_policy.set."+key]; !exists || actual != strconv.Quote(value) {
			t.Fatalf("command policy missing or incorrect for %s", key)
		}
	}
	if policy["shell_environment_policy.experimental_use_profile"] != "false" {
		t.Fatal("login profile import was not disabled")
	}
}

func TestRepositoryPreflightRejectsEachEscapedTool(t *testing.T) {
	for _, escaped := range []string{"gh", "git"} {
		t.Run(escaped, func(t *testing.T) {
			root := t.TempDir()
			iso := layout(filepath.Join(root, "fixture"), "/bin/true", "not-used")
			if err := prepareTree(iso); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(root, "outside")
			if err := os.Mkdir(outside, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"gh", "git"} {
				directory := iso.ToolBinDir
				if tool == escaped {
					directory = outside
				}
				if err := os.WriteFile(filepath.Join(directory, tool), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			_, err := checkRepositoryPreflight(context.Background(), iso, iso.ToolBinDir+":"+outside+":/usr/bin:/bin")
			if err == nil {
				t.Fatalf("preflight accepted %s outside the isolated tool directory", escaped)
			}
		})
	}
}
