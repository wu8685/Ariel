package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"testing"
	"time"
)

func TestP2LaurenRejectReturns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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
	defer stack.close()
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
	defer func() {
		if t.Failed() {
			_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
		}
		stack.stopAgent()
	}()
	owner, err := dialOwner(ctx, stack.wsURL(), stack.origin, stack.pin)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	run := &runner{ctx: ctx, stack: stack, client: owner, step: 10 * time.Second, fake: true, brainTurns: map[string]struct{}{}}
	if err := run.waitDevice(); err != nil {
		t.Fatal(err)
	}
	go func() {
		<-ctx.Done()
		stack.stopAgent()
		stack.stopRelay()
	}()
	done := make(chan error, 1)
	go func() {
		result := run.scenarioP2LaurenFlow()
		if result.Status != "pass" {
			done <- fmt.Errorf("scenario status=%s checks=%+v", result.Status, result.Checks)
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		var states string
		db, err := openStateDB(iso.DBPath)
		if err == nil {
			rows, queryErr := db.Query(`SELECT status,kind,decision FROM authorizations ORDER BY created_at`)
			if queryErr == nil {
				for rows.Next() {
					var status, kind, decision string
					_ = rows.Scan(&status, &kind, &decision)
					states += fmt.Sprintf(" %s/%s/%s", status, kind, decision)
				}
				rows.Close()
			}
			db.Close()
		}
		_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
		t.Fatalf("reject sequence did not finish: %v; authorization states:%s", ctx.Err(), states)
	}
}
