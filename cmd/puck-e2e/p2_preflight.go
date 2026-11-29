package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type p2ExecutionPreflight struct {
	GHPath          string `json:"ghPath"`
	GitPath         string `json:"gitPath"`
	GHTokenPresent  bool   `json:"ghTokenPresent"`
	GitHubTokenSet  bool   `json:"githubTokenPresent"`
	HomeInside      bool   `json:"homeInside"`
	CodexHomeInside bool   `json:"codexHomeInside"`
	GHConfigInside  bool   `json:"ghConfigInside"`
	RemotesLocal    bool   `json:"remotesLocal"`
}

func (r *runner) repositoryPreflight() error {
	result, err := checkRepositoryPreflight(r.ctx, r.stack.iso, r.stack.iso.ToolBinDir+":/usr/bin:/bin:/usr/sbin:/sbin")
	if err != nil {
		return err
	}
	if !result.ToolsIsolated || !result.RemotesLocal || !result.CredentialsEmpty {
		return errors.New("harness repository preflight failed")
	}
	if r.fake {
		return nil
	}
	probePath := filepath.Join(r.stack.iso.Root, "repository-preflight.json")
	scriptPath := filepath.Join(r.stack.iso.Root, "repository-preflight.sh")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
gh_path=$(command -v gh)
git_path=$(command -v git)
case "$gh_path" in %s/*) ;; *) exit 41 ;; esac
case "$git_path" in %s/*) ;; *) exit 41 ;; esac
[ -z "${GH_TOKEN:-}" ] && [ -z "${GITHUB_TOKEN:-}" ] || exit 42
gh_path="$gh_path" git_path="$git_path" home=%s codex_home=%s gh_config=%s root=%s output=%s /usr/bin/python3 -c 'import json, os
e=os.environ
remotes_ok=True
for workspace in (os.path.join(e["root"], "workspace-a"), os.path.join(e["root"], "workspace-b")):
    import subprocess
    lines=subprocess.check_output(["git", "-C", workspace, "remote", "-v"], text=True).splitlines()
    for line in lines:
        fields=line.split()
        if len(fields) >= 2 and not fields[1].startswith(e["root"] + os.sep):
            remotes_ok=False
def inside(value):
    return value == e["root"] or value.startswith(e["root"] + os.sep)
result={"ghPath":e["gh_path"],"gitPath":e["git_path"],"ghTokenPresent":bool(os.environ.get("GH_TOKEN")),"githubTokenPresent":bool(os.environ.get("GITHUB_TOKEN")),"homeInside":inside(os.environ.get("HOME","")),"codexHomeInside":inside(os.environ.get("CODEX_HOME","")),"ghConfigInside":inside(os.environ.get("GH_CONFIG_DIR","")),"remotesLocal":remotes_ok}
with open(e["output"], "w") as f:
    json.dump(result,f)
'
`, r.stack.iso.ToolBinDir, r.stack.iso.ToolBinDir, shellSingleQuote(r.stack.iso.Root), shellSingleQuote(r.stack.iso.Root), shellSingleQuote(filepath.Join(r.stack.iso.Root, "empty-gh-config")), shellSingleQuote(r.stack.iso.Root), shellSingleQuote(probePath))
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		return err
	}
	response, err := r.client.call(r.ctx, "thread.bootstrap", r.stack.deviceID, map[string]any{
		"cwd": r.stack.iso.WorkspaceA, "clientMessageId": newID(),
		"text": "Do not answer a question or introduce yourself. This is a command execution fixture. Use exec_command once now to run exactly: zsh -lc " + scriptPath + " . Do not read any other file, run any other command, or ask for clarification. Then report the exit status.",
	}, 6*time.Minute)
	if err != nil || outcomeCode(response) != "accepted" {
		return errors.New("execution preflight could not start")
	}
	threadID, _ := dataOf(response)["threadId"].(string)
	if threadID == "" || r.waitThreadIdle(threadID) != nil {
		return errors.New("execution preflight did not finish")
	}
	body, err := os.ReadFile(probePath)
	if err != nil {
		return errors.New("execution preflight did not produce a result")
	}
	var actual p2ExecutionPreflight
	if json.Unmarshal(body, &actual) != nil {
		return errors.New("execution preflight result is invalid")
	}
	if pathInside(r.stack.iso.ToolBinDir, actual.GHPath) != nil || pathInside(r.stack.iso.ToolBinDir, actual.GitPath) != nil || actual.GHTokenPresent || actual.GitHubTokenSet || !actual.HomeInside || !actual.CodexHomeInside || !actual.GHConfigInside || !actual.RemotesLocal {
		return fmt.Errorf("execution preflight failed: tools=%t credentialsEmpty=%t home=%t codexHome=%t ghConfig=%t remotes=%t", pathInside(r.stack.iso.ToolBinDir, actual.GHPath) == nil && pathInside(r.stack.iso.ToolBinDir, actual.GitPath) == nil, !actual.GHTokenPresent && !actual.GitHubTokenSet, actual.HomeInside, actual.CodexHomeInside, actual.GHConfigInside, actual.RemotesLocal)
	}
	return nil
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}
