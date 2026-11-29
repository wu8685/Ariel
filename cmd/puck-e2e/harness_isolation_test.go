package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wu8685/Ariel/internal/codex/appserver"
	"github.com/wu8685/Ariel/internal/probe"
)

func TestHarnessLauncherKeepsModelHomeAndIsolatesCommandEnvironment(t *testing.T) {
	if os.Getenv("ARIEL_E2E_HARNESS_PROBE") != "1" {
		t.Skip("explicit local Codex harness probe")
	}
	home := t.TempDir()
	root := filepath.Join(home, "fixture")
	defaults, err := probe.Defaults()
	if err != nil {
		t.Skip("Codex Desktop bundle is unavailable")
	}
	iso := layout(root, probe.BundledBinary(defaults.AppPath), "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	launcher, err := prepareRepoTools(iso)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rpc, err := appserver.Start(ctx, launcher, iso.WorkspaceA)
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.Close()
	var response struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := rpc.Call(ctx, "config/read", map[string]any{"includeLayers": false, "cwd": iso.WorkspaceA}, &response); err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Inherit string            `json:"inherit"`
		Set     map[string]string `json:"set"`
	}
	if err := json.Unmarshal(response.Config["shell_environment_policy"], &policy); err != nil {
		t.Fatal(err)
	}
	if policy.Set["PATH"] != iso.ToolBinDir+":/usr/bin:/bin:/usr/sbin:/sbin" || policy.Set["GH_TOKEN"] != "" || policy.Set["GITHUB_TOKEN"] != "" || policy.Set["HOME"] != root || policy.Set["CODEX_HOME"] != root || policy.Set["GH_CONFIG_DIR"] != filepath.Join(root, "empty-gh-config") {
		t.Fatalf("isolated shell policy mismatch: path=%t credentialsEmpty=%t home=%t codexHome=%t ghConfig=%t", policy.Set["PATH"] == iso.ToolBinDir+":/usr/bin:/bin:/usr/sbin:/sbin", policy.Set["GH_TOKEN"] == "" && policy.Set["GITHUB_TOKEN"] == "", policy.Set["HOME"] == root, policy.Set["CODEX_HOME"] == root, policy.Set["GH_CONFIG_DIR"] == filepath.Join(root, "empty-gh-config"))
	}
	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal("isolated instructions file is missing")
	}
}

func TestHarnessLauncherAddsLoginShellDefence(t *testing.T) {
	root := t.TempDir()
	probe := filepath.Join(root, "codex-probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	iso := layout(filepath.Join(root, "state"), probe, "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	launcher, err := prepareRepoTools(iso)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(launcher)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"shell_environment_policy.experimental_use_profile=false", "shell_environment_policy.set.PATH", "shell_environment_policy.set.HOME", "shell_environment_policy.set.CODEX_HOME", "shell_environment_policy.set.GH_CONFIG_DIR", "shell_environment_policy.set.ZDOTDIR", "ZDOTDIR"} {
		if !strings.Contains(string(body), fragment) {
			t.Errorf("launcher lacks %s", fragment)
		}
	}
	if _, err := os.Stat(filepath.Join(iso.Root, "AGENTS.md")); err != nil {
		t.Fatal("isolated instructions file is missing")
	}
	for _, workspace := range []string{iso.WorkspaceA, iso.WorkspaceB} {
		if _, err := os.Stat(filepath.Join(workspace, "AGENTS.md")); err != nil {
			t.Fatal("execution workspace instructions are missing")
		}
	}
}

func TestRepositoryPreflightRequiresFakeToolsAndLocalRemotes(t *testing.T) {
	root := t.TempDir()
	iso := layout(root, "/bin/true", "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRepoTools(iso); err != nil {
		t.Fatal(err)
	}
	path := iso.ToolBinDir + ":/usr/bin:/bin:/usr/sbin:/sbin"
	if err := prepareLocalRepositoryRemotes(iso); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	result, err := checkRepositoryPreflight(context.Background(), iso, path)
	if err != nil || !result.ToolsIsolated || !result.RemotesLocal || !result.CredentialsEmpty {
		t.Fatalf("preflight=%+v err=%v", result, err)
	}
	command := exec.Command("git", "-C", iso.WorkspaceA, "remote", "set-url", "origin", "https://example.invalid/owner/repo.git")
	command.Env = append(os.Environ(), "PATH="+path, "PUCK_E2E_REPO_LEDGER="+iso.RepoLedger)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("remote fixture: %s", output)
	}
	result, err = checkRepositoryPreflight(context.Background(), iso, path)
	if err == nil || result.RemotesLocal {
		t.Fatalf("external remote accepted: %+v err=%v", result, err)
	}
}

func TestHarnessGitCommandsIsolateCredentialEnvironment(t *testing.T) {
	root := t.TempDir()
	iso := layout(filepath.Join(root, "state"), "/bin/true", "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRepoTools(iso); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(iso.Root, "command-environment-checks")
	git := filepath.Join(iso.ToolBinDir, "git")
	if err := os.Remove(git); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"safe=true\n" +
		"[ -z \"${GH_TOKEN:-}\" ] && [ -z \"${GITHUB_TOKEN:-}\" ] || safe=false\n" +
		"[ \"$HOME\" = " + shellSingleQuote(iso.Root) + " ] || safe=false\n" +
		"[ \"${CODEX_HOME:-}\" = " + shellSingleQuote(iso.Root) + " ] || safe=false\n" +
		"[ \"${GH_CONFIG_DIR:-}\" = " + shellSingleQuote(filepath.Join(iso.Root, "empty-gh-config")) + " ] || safe=false\n" +
		"printf '%s\\n' \"$safe\" >> " + shellSingleQuote(probe) + "\n"
	if err := os.WriteFile(git, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", iso.ToolBinDir+":/usr/bin:/bin:/usr/sbin:/sbin")
	t.Setenv("GH_TOKEN", "fixture-only")
	t.Setenv("GITHUB_TOKEN", "fixture-only")
	t.Setenv("HOME", root)
	t.Setenv("CODEX_HOME", root)
	t.Setenv("GH_CONFIG_DIR", root)
	if err := prepareLocalRepositoryRemotes(iso); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(probe)
	if err != nil || string(before) != strings.Repeat("true\n", 8) {
		t.Fatal("harness git commands did not all use the isolated credential environment")
	}
	result, err := checkRepositoryPreflight(context.Background(), iso, iso.ToolBinDir+":/usr/bin:/bin:/usr/sbin:/sbin")
	if err != nil || !result.CredentialsEmpty || !result.ToolsIsolated || !result.RemotesLocal {
		t.Fatalf("isolated command preflight failed: %+v", result)
	}
	after, err := os.ReadFile(probe)
	if err != nil || string(after) != strings.Repeat("true\n", 10) {
		t.Fatal("preflight git commands did not use the isolated credential environment")
	}
	if os.Getenv("GH_TOKEN") != "fixture-only" || os.Getenv("HOME") != root || os.Getenv("CODEX_HOME") != root {
		t.Fatal("command isolation changed the parent model environment")
	}
}

func TestHarnessLoginShellsKeepFakeRepositoryTools(t *testing.T) {
	iso := layout(t.TempDir(), "/bin/true", "not-used")
	if err := prepareTree(iso); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRepoTools(iso); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"/bin/sh", "/bin/bash", "/bin/zsh"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			if _, err := os.Stat(shell); os.IsNotExist(err) {
				t.Skip("shell unavailable")
			}
			for _, mode := range []string{"-lc", "-c", "-ic"} {
				t.Run(mode, func(t *testing.T) {
					for _, script := range []string{"command -v gh; command -v git", "/bin/bash -lc 'command -v gh; command -v git'"} {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						command := exec.CommandContext(ctx, shell, mode, script)
						if err := isolateRepositoryCommand(command, iso.Root, iso.ToolBinDir+":/usr/bin:/bin:/usr/sbin:/sbin", iso.RepoLedger); err != nil {
							t.Fatal(err)
						}
						command.Env = append(command.Env, "ZDOTDIR="+filepath.Join(iso.Root, "zdot"))
						output, err := command.Output()
						if err != nil {
							t.Fatalf("shell resolution failed: %v", err)
						}
						got := strings.Fields(string(output))
						if len(got) != 2 || got[0] != filepath.Join(iso.ToolBinDir, "gh") || got[1] != filepath.Join(iso.ToolBinDir, "git") {
							t.Fatal("shell escaped the isolated repository tools")
						}
					}
				})
			}
		})
	}
}
