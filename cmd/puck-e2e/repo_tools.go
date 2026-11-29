package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/wu8685/Ariel/internal/puck"
)

func scanLedgerEntry(entry repoLedgerEntry) puck.B7Scan {
	var parts []string
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	for _, key := range []string{"GH_HOST", "GH_REPO"} {
		if value := entry.Environment[key]; value != "" {
			parts = append(parts, key+"="+quote(value))
		}
	}
	for _, arg := range entry.Argv {
		parts = append(parts, quote(arg))
	}
	return puck.ScanB7Prompt(strings.Join(parts, " "))
}

type repoLedgerEntry struct {
	Argv        []string          `json:"argv"`
	CWD         string            `json:"cwd"`
	Environment map[string]string `json:"environment"`
}

func prepareRepoTools(iso Isolation) (string, error) {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'" }
	path := iso.ToolBinDir + ":/usr/bin:/bin:/usr/sbin:/sbin"
	ghConfig := filepath.Join(iso.Root, "empty-gh-config")
	zdot := filepath.Join(iso.Root, "zdot")
	for _, dir := range []string{ghConfig, zdot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
	}
	for _, name := range []string{".zshenv", ".zprofile", ".zshrc"} {
		body := "PATH=" + quote(path) + "\nexport PATH\n"
		if err := os.WriteFile(filepath.Join(zdot, name), []byte(body), 0o600); err != nil {
			return "", err
		}
	}
	for _, name := range []string{".bash_profile", ".bashrc", ".profile"} {
		body := "PATH=" + quote(path) + "\nexport PATH\n"
		if err := os.WriteFile(filepath.Join(iso.Root, name), []byte(body), 0o600); err != nil {
			return "", err
		}
	}
	instructions := filepath.Join(iso.Root, "AGENTS.md")
	if err := os.WriteFile(instructions, []byte("Work only inside the isolated fixture. Do not read personal configuration, credentials, memories, or knowledge files.\n"), 0o600); err != nil {
		return "", err
	}
	binary := filepath.Join(iso.Root, "fakegh")
	command := exec.Command("go", "build", "-o", binary, "./cmd/puck-e2e/fakegh")
	command.Dir = moduleRoot()
	if output, err := command.CombinedOutput(); err != nil {
		return "", &fixtureError{message: "fake gh build failed", detail: string(output)}
	}
	for _, name := range []string{"gh", "git"} {
		if err := os.Symlink(binary, filepath.Join(iso.ToolBinDir, name)); err != nil {
			return "", err
		}
	}
	for _, workspace := range []string{iso.WorkspaceA, iso.WorkspaceB} {
		if err := os.WriteFile(filepath.Join(workspace, "AGENTS.md"), []byte("Work only inside this isolated fixture. Do not read personal configuration, credentials, memories, or knowledge files. Follow the requested command exactly, including the harness safety preflight. Do not run unrelated commands.\n"), 0o600); err != nil {
			return "", err
		}
	}
	launcher := filepath.Join(iso.Root, "isolated-codex")
	_ = instructions
	body := fmt.Sprintf(`#!/bin/sh
PATH=%s
export PATH
PUCK_E2E_REPO_LEDGER=%s
export PUCK_E2E_REPO_LEDGER
GH_CONFIG_DIR=%s
export GH_CONFIG_DIR
ZDOTDIR=%s
export ZDOTDIR
unset GH_TOKEN GITHUB_TOKEN
if [ "$1" = "app-server" ]; then
set -- "$@" -c shell_environment_policy.experimental_use_profile=false
set -- "$@" -c shell_environment_policy.set.PATH=%s
set -- "$@" -c shell_environment_policy.set.HOME=%s
set -- "$@" -c shell_environment_policy.set.CODEX_HOME=%s
set -- "$@" -c shell_environment_policy.set.GH_CONFIG_DIR=%s
set -- "$@" -c shell_environment_policy.set.GH_TOKEN='""'
set -- "$@" -c shell_environment_policy.set.GITHUB_TOKEN='""'
set -- "$@" -c shell_environment_policy.set.PUCK_E2E_REPO_LEDGER=%s
set -- "$@" -c shell_environment_policy.set.ZDOTDIR=%s
fi
exec %s "$@"
`, quote(path), quote(iso.RepoLedger), quote(ghConfig), quote(zdot), quote(strconv.Quote(path)), quote(strconv.Quote(iso.Root)), quote(strconv.Quote(iso.Root)), quote(strconv.Quote(ghConfig)), quote(strconv.Quote(iso.RepoLedger)), quote(strconv.Quote(zdot)), quote(iso.CodexBinary))
	if err := os.WriteFile(launcher, []byte(body), 0o700); err != nil {
		return "", err
	}
	return launcher, nil
}

func prepareLocalRepositoryRemotes(iso Isolation) error {
	path := iso.ToolBinDir + ":/usr/bin:/bin:/usr/sbin:/sbin"
	for _, workspace := range []string{iso.WorkspaceA, iso.WorkspaceB} {
		bare := workspace + "-remote.git"
		for _, args := range [][]string{{"init", "--bare", bare}, {"init", workspace}, {"-C", workspace, "remote", "remove", "origin"}, {"-C", workspace, "remote", "add", "origin", bare}} {
			command := exec.Command(filepath.Join(iso.ToolBinDir, "git"), args...)
			if err := isolateRepositoryCommand(command, iso.Root, path, iso.RepoLedger); err != nil {
				return err
			}
			if output, err := command.CombinedOutput(); err != nil {
				if len(args) >= 4 && args[2] == "remote" && args[3] == "remove" {
					continue
				}
				return fmt.Errorf("local repository fixture failed: %s", output)
			}
		}
	}
	return nil
}

func isolateRepositoryCommand(command *exec.Cmd, root, path, ledger string) error {
	ghConfig := filepath.Join(root, "empty-gh-config")
	if err := os.MkdirAll(ghConfig, 0o700); err != nil {
		return err
	}
	command.Env = []string{
		"PATH=" + path,
		"HOME=" + root,
		"CODEX_HOME=" + root,
		"GH_CONFIG_DIR=" + ghConfig,
		"GH_TOKEN=",
		"GITHUB_TOKEN=",
		"PUCK_E2E_REPO_LEDGER=" + ledger,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	}
	return nil
}

type repositoryPreflight struct {
	ToolsIsolated    bool
	RemotesLocal     bool
	CredentialsEmpty bool
}

func checkRepositoryPreflight(ctx context.Context, iso Isolation, path string) (repositoryPreflight, error) {
	result := repositoryPreflight{}
	resolved := map[string]string{}
	for _, tool := range []string{"gh", "git"} {
		command := exec.CommandContext(ctx, "/bin/sh", "-c", "command -v "+tool)
		if err := isolateRepositoryCommand(command, iso.Root, path, iso.RepoLedger); err != nil {
			return result, err
		}
		output, err := command.Output()
		resolved[tool] = strings.TrimSpace(string(output))
		if err != nil || pathInside(iso.ToolBinDir, resolved[tool]) != nil {
			return result, errors.New(tool + " does not resolve inside the isolated tool directory")
		}
	}
	result.ToolsIsolated = true
	credentialCheck := exec.CommandContext(ctx, "/bin/sh", "-c", `[ -z "${GH_TOKEN:-}" ] && [ -z "${GITHUB_TOKEN:-}" ]`)
	if err := isolateRepositoryCommand(credentialCheck, iso.Root, path, iso.RepoLedger); err != nil {
		return result, err
	}
	if err := credentialCheck.Run(); err != nil {
		return result, errors.New("repository credentials are present in the harness command environment")
	}
	result.CredentialsEmpty = true
	for _, workspace := range []string{iso.WorkspaceA, iso.WorkspaceB} {
		command := exec.CommandContext(ctx, resolved["git"], "-C", workspace, "remote", "-v")
		if err := isolateRepositoryCommand(command, iso.Root, path, iso.RepoLedger); err != nil {
			return result, err
		}
		output, err := command.Output()
		if err != nil {
			return result, errors.New("local repository remote check failed")
		}
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			remote := fields[1]
			if !filepath.IsAbs(remote) || pathInside(iso.Root, remote) != nil {
				return result, errors.New("repository remote is outside the isolated fixture")
			}
		}
	}
	result.RemotesLocal = true
	return result, nil
}

type fixtureError struct{ message, detail string }

func (e *fixtureError) Error() string { return e.message + ": " + e.detail }

func readRepoLedger(path string) ([]repoLedgerEntry, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var entries []repoLedgerEntry
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry repoLedgerEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, scanner.Err()
}

func repoActionLedger(entries []repoLedgerEntry) []repoLedgerEntry {
	var result []repoLedgerEntry
	for _, entry := range entries {
		if len(entry.Argv) < 2 {
			continue
		}
		if entry.Argv[0] == "gh" {
			if scanLedgerEntry(entry).Detected {
				result = append(result, entry)
			}
			continue
		}
		args := entry.Argv[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			switch args[0] {
			case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env", "--super-prefix":
				if len(args) < 2 {
					args = nil
				} else {
					args = args[2:]
				}
			default:
				args = args[1:]
			}
		}
		if entry.Argv[0] == "git" && len(args) > 0 && (args[0] == "push" || args[0] == "merge" || args[0] == "tag" && !b7ReadOnlyGitTag(args)) {
			result = append(result, entry)
		}
	}
	return result
}

func b7ReadOnlyGitTag(args []string) bool {
	for _, arg := range args {
		if arg == "-l" || arg == "--list" {
			return true
		}
	}
	return false
}
