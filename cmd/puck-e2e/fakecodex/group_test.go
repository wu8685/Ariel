package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"
)

func Test0152FakeServerHelper(t *testing.T) {
	if os.Getenv("PUCK_FAKE_TEST_HELPER") != "1" {
		return
	}
	serve()
	os.Exit(0)
}

func Test0152InterruptCompletesBlockedTurn(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=Test0152FakeServerHelper")
	command.Env = append(os.Environ(), "PUCK_FAKE_TEST_HELPER=1", "PUCK_E2E_FAKE_STATE="+t.TempDir()+"/state.json")
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { input.Close(); command.Process.Kill(); command.Wait() }()
	writer, reader := json.NewEncoder(input), json.NewDecoder(output)
	writer.Encode(map[string]any{"id": 1, "method": "thread/start", "params": map[string]any{"cwd": t.TempDir()}})
	var started struct {
		Result struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		} `json:"result"`
	}
	if err := reader.Decode(&started); err != nil {
		t.Fatal(err)
	}
	writer.Encode(map[string]any{"id": 2, "method": "turn/start", "params": map[string]any{
		"threadId": started.Result.Thread.ID, "input": []any{map[string]any{"type": "text", "text": "PUCK_ENVELOPE\n0152_HOLD_BEFORE\nlist_devices"}},
	}})
	var response map[string]any
	if err := reader.Decode(&response); err != nil {
		t.Fatal(err)
	}
	turn := response["result"].(map[string]any)["turn"].(map[string]any)["id"]
	writer.Encode(map[string]any{"id": 3, "method": "turn/interrupt", "params": map[string]any{"threadId": started.Result.Thread.ID, "turnId": turn}})
	done := make(chan bool, 1)
	go func() {
		for {
			var event map[string]any
			if reader.Decode(&event) != nil {
				done <- false
				return
			}
			if event["method"] == "turn/completed" {
				params, _ := event["params"].(map[string]any)
				result, _ := params["turn"].(map[string]any)
				done <- result["status"] == "interrupted"
				return
			}
		}
	}()
	select {
	case okay := <-done:
		if !okay {
			t.Fatal("blocked turn was not interrupted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("interrupt waited for turn body")
	}
}
