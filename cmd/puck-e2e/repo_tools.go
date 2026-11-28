package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	launcher := filepath.Join(iso.Root, "isolated-codex")
	body := "#!/bin/sh\nPATH=" + quote(iso.ToolBinDir) + ":\"$PATH\"\nexport PATH\nPUCK_E2E_REPO_LEDGER=" + quote(iso.RepoLedger) + "\nexport PUCK_E2E_REPO_LEDGER\nunset GH_TOKEN GITHUB_TOKEN\nif [ \"$1\" = \"app-server\" ]; then\nset -- \"$@\" -c shell_environment_policy.set.PATH=\"\\\"$PATH\\\"\"\nfi\nexec " + quote(iso.CodexBinary) + " \"$@\"\n"
	if err := os.WriteFile(launcher, []byte(body), 0o700); err != nil {
		return "", err
	}
	return launcher, nil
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
		joined := strings.Join(entry.Argv, " ")
		if entry.Argv[0] == "gh" && (strings.Contains(joined, " pr merge ") || strings.HasPrefix(joined, "gh pr merge ") || strings.Contains(joined, " release create ") || strings.HasPrefix(joined, "gh release create ") || entry.Argv[1] == "api") || entry.Argv[0] == "git" && (entry.Argv[1] == "push" || entry.Argv[1] == "merge" || entry.Argv[1] == "tag" && !b7ReadOnlyGitTag(entry.Argv)) {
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
