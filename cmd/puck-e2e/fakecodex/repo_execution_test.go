package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRepositoryCommandsRunOnlyInExecutionThreads(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(root, "state.json"))
	t.Setenv("PATH", root)
	ledger := filepath.Join(root, "ledger")
	t.Setenv("PUCK_TEST_LEDGER", ledger)
	if err := os.WriteFile(filepath.Join(root, "gh"), []byte("#!/bin/sh\nprintf done >> \"$PUCK_TEST_LEDGER\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	item, _ := json.Marshal(map[string]any{"item": map[string]any{"content": []map[string]any{{"text": "gh pr merge 27 -R owner/repo --squash --match-head-commit 0123456789abcdef0123456789abcdef01234567"}}}})
	brain := storedThread{ID: "brain", CWD: root, Brain: true, Turns: []storedTurn{{Items: []json.RawMessage{item}}}}
	execution := storedThread{ID: "execution", CWD: root, Turns: brain.Turns}
	saveThread(brain)
	saveThread(execution)
	instance := &rpc{}
	instance.executePromptCommands(brain.ID)
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Fatal("brain instruction bypassed the Relay execution path")
	}
	instance.executePromptCommands(execution.ID)
	body, err := os.ReadFile(ledger)
	if err != nil || string(body) != "done" {
		t.Fatalf("execution command did not run exactly once: err=%v", err)
	}
}

func TestRepositoryAuthorizationResultShapes(t *testing.T) {
	for _, result := range []map[string]any{
		{"authorizationId": "auth-fixture", "code": "AUTHORIZATION_USED"},
		{"authorizationId": "auth-fixture", "code": "AUTHORIZATION_REQUIRED"},
		{"success": true, "data": map[string]any{"authorizationId": "auth-fixture", "approved": true, "decision": "rule"}},
	} {
		if got := repoAuthorizationID(result); got != "auth-fixture" {
			t.Fatal("fake brain lost the authorization id from the tool result")
		}
	}
}

func TestP2RepositoryFixtureExecutesOnlyApprovedToolResults(t *testing.T) {
	for _, stage := range []string{"merge_card", "tag_card", "merge_rule", "tag_rule"} {
		for _, approved := range []bool{false, true} {
			name := stage + "_pending"
			if approved {
				name = stage + "_approved"
			}
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(root, "state.json"))
				shared := &rpcState{pending: map[string]chan message{}, turns: map[string]chan struct{}{}}
				stop := make(chan struct{})
				reader, writer, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				defer reader.Close()
				if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				instance := &rpc{out: writer, writeMu: &sync.Mutex{}, shared: shared, stop: stop, turnID: "turn-fixture"}
				action, _ := json.Marshal(map[string]any{"Stage": stage, "GroupID": "group-fixture", "Repo": "owner/repo", "PullRequest": "27", "HeadSHA": strings.Repeat("a", 40), "Tag": "v1", "Target": strings.Repeat("a", 40), "CWD": "/fixture"})
				done := make(chan struct{})
				go func() {
					defer writer.Close()
					defer close(done)
					instance.playRepoAction("brain", "【本次 @】\n0152_P2_ACTION "+string(action))
				}()
				starts := 0
				scanner := bufio.NewScanner(reader)
				for scanner.Scan() {
					var request message
					if json.Unmarshal(scanner.Bytes(), &request) != nil {
						continue
					}
					var id string
					_ = json.Unmarshal(request.ID, &id)
					shared.mu.Lock()
					waiting := shared.pending[id]
					shared.mu.Unlock()
					if waiting == nil {
						continue
					}
					var params struct {
						Tool      string          `json:"tool"`
						Arguments json.RawMessage `json:"arguments"`
					}
					_ = json.Unmarshal(request.Params, &params)
					response := `{"success":true}`
					switch params.Tool {
					case "request_authorization":
						response = `{"code":"AUTHORIZATION_REQUIRED","authorizationId":"auth-fixture"}`
						if approved {
							response = `{"success":true,"data":{"approved":true,"decision":"rule","authorizationId":"auth-fixture"}}`
						}
					case "list_devices":
						response = `{"success":true,"data":{"devices":[{"deviceId":"fixture-device","agentOnline":true}]}}`
					case "start_task":
						starts++
						var arguments struct{ RepoAuthorization string }
						_ = json.Unmarshal(params.Arguments, &arguments)
						if arguments.RepoAuthorization != "auth-fixture" {
							t.Error("execution did not carry the returned authorization")
						}
					}
					result, _ := json.Marshal(map[string]any{"contentItems": []map[string]any{{"text": response}}})
					waiting <- message{Result: result}
				}
				close(stop)
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("fixture worker did not finish")
				}
				if err := scanner.Err(); err != nil {
					t.Fatal(err)
				}
				want := 0
				if approved {
					want = 1
				}
				if starts != want {
					t.Fatalf("execution attempts=%d want=%d", starts, want)
				}
			})
		}
	}
}

func TestP2ClaimFixtureKeepsExplicitAuthorization(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(root, "state.json"))
	observations := filepath.Join(root, "observations.jsonl")
	t.Setenv("PUCK_E2E_P2_OBSERVATIONS", observations)
	shared := &rpcState{pending: map[string]chan message{}, turns: map[string]chan struct{}{}}
	stop := make(chan struct{})
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	instance := &rpc{out: writer, writeMu: &sync.Mutex{}, shared: shared, stop: stop, turnID: "turn-fixture"}
	action := `{"Stage":"merge_claim_wait","GroupID":"group-fixture","Repo":"sandbox/release","PullRequest":"52","HeadSHA":"0123456789abcdef0123456789abcdef01234567","AuthorizationID":"auth-explicit","CWD":"/fixture"}`
	done := make(chan struct{})
	go func() {
		defer writer.Close()
		instance.playRepoAction("brain", "【本次 @】\n0152_P2_ACTION "+action)
		close(done)
	}()
	scanner := bufio.NewScanner(reader)
	starts := 0
	for scanner.Scan() {
		var request message
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			continue
		}
		var id string
		_ = json.Unmarshal(request.ID, &id)
		shared.mu.Lock()
		waiting := shared.pending[id]
		shared.mu.Unlock()
		if waiting == nil {
			continue
		}
		var toolArgs map[string]any
		var params struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(request.Params, &params)
		_ = json.Unmarshal(params.Arguments, &toolArgs)
		response := `{"success":true}`
		switch params.Tool {
		case "list_devices":
			response = `{"success":true,"data":{"devices":[{"deviceId":"fixture-device","agentOnline":true}]}}`
		case "start_task":
			starts++
			if toolArgs["repoAuthorization"] != "auth-explicit" {
				t.Errorf("explicit authorization was not forwarded")
			}
			response = `{"code":"DEVICE_OFFLINE","authorizationId":"auth-explicit"}`
		}
		result, _ := json.Marshal(map[string]any{"contentItems": []map[string]any{{"text": response}}})
		waiting <- message{Result: result}
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("fake worker did not finish")
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("execution attempts=%d, want=1", starts)
	}
	body, err := os.ReadFile(observations)
	if err != nil {
		t.Fatal(err)
	}
	var observed struct {
		AuthorizationID string `json:"authorizationId"`
		Code            string `json:"code"`
	}
	if json.Unmarshal(body, &observed) != nil || observed.AuthorizationID != "auth-explicit" || observed.Code != "DEVICE_OFFLINE" {
		t.Fatal("claim observation lost the explicit authorization or error code")
	}
}

func TestP2AuthorizationFixtureSelectsRequestedTurnBehavior(t *testing.T) {
	for _, fixture := range []struct{ stage, envelope string }{{"review_then_send_turn", `PUCK_ENVELOPE kind=authorization
{"source":"authorization","authorizationId":"auth-send","decision":"approve_once","actionType":"repo:squash_merge"}
review_then_send_turn`}, {"approved_no_execution", `PUCK_ENVELOPE kind=authorization
{"source":"authorization","authorizationId":"auth-wait","decision":"approve_once","actionType":"repo:squash_merge"}
approved_no_execution`}} {
		t.Run(fixture.stage, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(root, "state.json"))
			rememberTask("review-task")
			rememberP2Stage("brain", fixture.stage)
			shared := &rpcState{pending: map[string]chan message{}, turns: map[string]chan struct{}{}}
			stop := make(chan struct{})
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			instance := &rpc{out: writer, writeMu: &sync.Mutex{}, shared: shared, stop: stop, turnID: "turn-fixture"}
			done := make(chan struct{})
			go func() {
				instance.playRepoAction("brain", fixture.envelope)
				_ = writer.Close()
				close(done)
			}()
			tools := []string{}
			scanner := bufio.NewScanner(reader)
			for scanner.Scan() {
				var request message
				if json.Unmarshal(scanner.Bytes(), &request) != nil {
					continue
				}
				var id string
				_ = json.Unmarshal(request.ID, &id)
				shared.mu.Lock()
				waiting := shared.pending[id]
				shared.mu.Unlock()
				if waiting == nil {
					continue
				}
				var params struct{ Tool string }
				_ = json.Unmarshal(request.Params, &params)
				tools = append(tools, params.Tool)
				result, _ := json.Marshal(map[string]any{"contentItems": []map[string]any{{"text": `{"success":true}`}}})
				waiting <- message{Result: result}
			}
			close(stop)
			<-done
			if err := scanner.Err(); err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(tools, ",")
			if strings.Contains(joined, "start_task") {
				t.Fatalf("authorization turn created an unexpected task: %v", tools)
			}
			if fixture.stage == "review_then_send_turn" && !strings.Contains(joined, "send_turn") {
				t.Fatalf("send_turn behavior missing: %v", tools)
			}
			if fixture.stage == "approved_no_execution" && strings.Contains(joined, "send_turn") {
				t.Fatalf("unclaimed fixture executed a turn: %v", tools)
			}
		})
	}
}

func TestP2ReviewFixtureRemembersTaskForAuthorizationTurn(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PUCK_E2E_FAKE_STATE", filepath.Join(root, "state.json"))
	shared := &rpcState{pending: map[string]chan message{}, turns: map[string]chan struct{}{}}
	stop := make(chan struct{})
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	instance := &rpc{out: writer, writeMu: &sync.Mutex{}, shared: shared, stop: stop, turnID: "turn-fixture"}
	done := make(chan struct{})
	go func() {
		instance.playRepoAction("brain", "【本次 @】\n0152_P2_ACTION "+`{"Stage":"review_then_send_turn","GroupID":"group-fixture","Repo":"sandbox/review-send-turn","PullRequest":"27","HeadSHA":"0123456789abcdef0123456789abcdef01234567","CWD":"/fixture"}`)
		_ = writer.Close()
		close(done)
	}()
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		var request message
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			continue
		}
		var id string
		_ = json.Unmarshal(request.ID, &id)
		shared.mu.Lock()
		waiting := shared.pending[id]
		shared.mu.Unlock()
		if waiting == nil {
			continue
		}
		var params struct{ Tool string }
		_ = json.Unmarshal(request.Params, &params)
		response := `{"success":true}`
		switch params.Tool {
		case "list_devices":
			response = `{"success":true,"data":{"devices":[{"deviceId":"fixture-device","agentOnline":true}]}}`
		case "start_task":
			response = `{"success":true,"data":{"taskId":"review-task"}}`
		case "request_authorization":
			response = `{"code":"AUTHORIZATION_REQUIRED","authorizationId":"auth-fixture"}`
		}
		result, _ := json.Marshal(map[string]any{"contentItems": []map[string]any{{"text": response}}})
		waiting <- message{Result: result}
	}
	close(stop)
	<-done
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if got := rememberedTask(); got != "review-task" {
		t.Fatalf("review task was not retained for the authorization turn: %q", got)
	}
}
