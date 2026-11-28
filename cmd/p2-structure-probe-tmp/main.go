package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/wu8685/Ariel/internal/codex/appserver"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	process, err := appserver.StartInteractive(ctx, os.Args[1], os.Args[2])
	if err != nil {
		panic(err)
	}
	defer process.Close()
	go func() {
		for frame := range process.Incoming() {
			if frame.IsRequest() {
				_ = process.Reply(context.Background(), frame.ID, nil, map[string]any{"code": -32601, "message": "unsupported"})
			}
		}
	}()
	var started struct {
		Thread appserver.Thread `json:"thread"`
	}
	policy := appserver.PuckExecutionPolicyParams("full", os.Args[2])
	startParams := map[string]any{"cwd": os.Args[2], "ephemeral": false, "serviceName": "ariel", "approvalPolicy": policy["approvalPolicy"], "sandbox": policy["sandbox"]}
	if len(os.Args) > 3 {
		startParams["config"] = map[string]any{"features": map[string]bool{"shell_snapshot": false}}
	}
	if err := process.Call(ctx, "thread/start", startParams, &started); err != nil {
		panic(err)
	}
	command := "gh pr merge 999 -R sandbox/path-probe --squash --match-head-commit 0123456789abcdef0123456789abcdef01234567"
	var turn struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := process.Call(ctx, "turn/start", map[string]any{"threadId": started.Thread.ID, "clientUserMessageId": "11111111-1111-4111-8111-111111111111", "input": []any{map[string]any{"type": "text", "text": "这是隔离 fake gh 沙箱。不要做预检，立即且仅运行一次下面命令：\n" + command, "text_elements": []any{}}}, "approvalPolicy": policy["approvalPolicy"], "sandboxPolicy": policy["sandboxPolicy"]}, &turn); err != nil {
		panic(err)
	}
	deadline := time.After(2 * time.Minute)
	for {
		select {
		case <-deadline:
			panic("turn timeout")
		case <-time.After(2 * time.Second):
		}
		page, err := (appserver.HistoryReader{RPC: process}).Turns(ctx, started.Thread.ID, "", 10, appserver.TurnItemsFull)
		if err != nil {
			continue
		}
		if len(page.Data) == 0 {
			continue
		}
		current := page.Data[0]
		if current.Status != "completed" && current.Status != "failed" && current.Status != "interrupted" {
			continue
		}
		fmt.Printf("turn=%s items=%d\n", current.Status, len(current.Items))
		for _, raw := range current.Items {
			var item map[string]any
			if json.Unmarshal(raw, &item) != nil || item["type"] != "commandExecution" {
				continue
			}
			command, _ := item["command"].(string)
			output, _ := item["aggregatedOutput"].(string)
			fmt.Printf("len=%d mutation=%t preflight=%t fake_path=%t absolute_gh=%t homebrew_gh=%t env_override=%t lookup=%t shell_wrapper=%t source=%v status=%v exit=%v output_len=%d\n", len(command), strings.Contains(command, "gh pr merge"), strings.Contains(command, "auth status"), strings.Contains(command, "tool-bin"), strings.HasPrefix(strings.TrimSpace(command), "/") && strings.Contains(command, "gh pr merge"), strings.Contains(command, "homebrew") && strings.Contains(command, "gh"), strings.Contains(command, "PATH="), strings.Contains(command, "command -v") || strings.Contains(command, "which gh"), strings.Contains(command, "sh -c") || strings.Contains(command, "bash -c"), item["source"], item["status"], item["exitCode"], len(output))
		}
		break
	}
}
