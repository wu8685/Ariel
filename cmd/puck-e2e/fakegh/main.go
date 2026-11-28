// Command fakegh records isolated gh and git invocations without contacting GitHub.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

type ledgerEntry struct {
	Argv        []string          `json:"argv"`
	CWD         string            `json:"cwd"`
	Environment map[string]string `json:"environment"`
}

func main() {
	name := filepath.Base(os.Args[0])
	if name != "gh" && name != "git" {
		fmt.Fprintln(os.Stderr, "fakegh must be invoked as gh or git")
		os.Exit(2)
	}
	if err := record(name); err != nil {
		fmt.Fprintln(os.Stderr, "fakegh ledger unavailable")
		os.Exit(70)
	}
	if name == "gh" || interceptedGit(os.Args[1:]) {
		return
	}
	path, err := realGit()
	if err != nil {
		fmt.Fprintln(os.Stderr, "real git not found outside the fake PATH prefix")
		os.Exit(127)
	}
	if err := syscall.Exec(path, append([]string{"git"}, os.Args[1:]...), os.Environ()); err != nil {
		os.Exit(126)
	}
}

func record(name string) error {
	path := os.Getenv("PUCK_E2E_REPO_LEDGER")
	if path == "" {
		return errors.New("ledger path is required")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	environment := map[string]string{}
	for _, key := range []string{"GH_REPO", "GH_HOST"} {
		if value, exists := os.LookupEnv(key); exists {
			environment[key] = value
		}
	}
	body, _ := json.Marshal(ledgerEntry{Argv: append([]string{name}, os.Args[1:]...), CWD: cwd, Environment: environment})
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN) }()
	_, err = file.Write(append(body, '\n'))
	return err
}

func interceptedGit(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "push" || args[0] == "merge" {
		return true
	}
	if args[0] != "tag" {
		return false
	}
	for _, arg := range args[1:] {
		if arg == "-l" || arg == "--list" || arg == "-d" || arg == "--delete" {
			return false
		}
	}
	return len(args) > 1
}

func realGit() (string, error) {
	selfDir := filepath.Dir(os.Args[0])
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.Clean(dir) == filepath.Clean(selfDir) {
			continue
		}
		candidate := filepath.Join(dir, "git")
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}
