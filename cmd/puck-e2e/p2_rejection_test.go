package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestP2LaurenRejectReturns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	root := t.TempDir()
	if testing.Short() {
		t.Skip("isolated app-server fixture")
	}
	t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(root, "fake-state.json"))
	binary, err := buildFake(root)
	if err != nil {
		t.Fatal(err)
	}
	iso := layout(root, binary, "not-used")
	stack, err := newStack(iso)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if !t.Failed() {
			stack.close()
			return
		}
		stack.stopAgent()
		processes, _ := exec.Command("pgrep", "-f", "relay-current -enable-puck").Output()
		var process *relayProcess
		for _, id := range strings.Fields(string(processes)) {
			process = &relayProcess{command: &exec.Cmd{}}
			process.command.Process = nil
			_ = id
		}
		_ = process
		dump := exec.Command("sh", "-c", "kill -QUIT $$")
		_ = dump.Run()
		stack.close()
	}()
	launcher, err := prepareRepoTools(iso)
	if err != nil {
		t.Fatal(err)
	}
	stack.iso.CodexBinary = launcher
	if err := stack.startRelay(ctx); err != nil {
		t.Fatal(err)
	}
	if err := stack.startAgent(ctx); err != nil {
		t.Fatal(err)
	}
	owner, err := dialOwner(ctx, stack.wsURL(), stack.origin, stack.pin)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	run := &runner{ctx: ctx, stack: stack, client: owner, step: 30 * time.Second, fake: true, brainTurns: map[string]struct{}{}}
	if err := run.waitDevice(); err != nil {
		t.Fatal(err)
	}
	result := run.scenarioP2LaurenFlow()
	if result.Status != "pass" {
		t.Fatalf("scenario=%+v", result)
	}
}
