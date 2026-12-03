package desktopagent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wu8685/Ariel/internal/codex/appserver"
	"github.com/wu8685/Ariel/internal/puck/toolcontract"
)

type fakeBrainProcess struct {
	mu       sync.Mutex
	calls    []brainCall
	incoming chan brainFrame
	done     chan struct{}
	replies  []string
	callErr  error
	exitTurn bool
}
type brainCall struct {
	method string
	params map[string]any
}

func newFakeBrainProcess() *fakeBrainProcess {
	return &fakeBrainProcess{incoming: make(chan brainFrame, 8), done: make(chan struct{})}
}
func (f *fakeBrainProcess) Call(_ context.Context, method string, params any, result any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.callErr != nil && method == "thread/resume" {
		return f.callErr
	}
	encoded, _ := json.Marshal(params)
	var values map[string]any
	_ = json.Unmarshal(encoded, &values)
	f.calls = append(f.calls, brainCall{method, values})
	if method == "thread/start" {
		_ = json.Unmarshal([]byte(`{"thread":{"id":"brain-thread","cwd":"`+values["cwd"].(string)+`"}}`), result)
	}
	if method == "turn/start" {
		_ = json.Unmarshal([]byte(`{"turn":{"id":"brain-turn"}}`), result)
		if f.exitTurn {
			f.exit()
		}
	}
	return nil
}
func (f *fakeBrainProcess) Incoming() <-chan brainFrame { return f.incoming }
func (f *fakeBrainProcess) Reply(_ context.Context, _ json.RawMessage, result any, _ any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := json.Marshal(result)
	f.replies = append(f.replies, string(body))
	return nil
}
func (f *fakeBrainProcess) replyCount() int       { f.mu.Lock(); defer f.mu.Unlock(); return len(f.replies) }
func (f *fakeBrainProcess) Done() <-chan struct{} { return f.done }
func (f *fakeBrainProcess) Close() error          { return nil }
func (f *fakeBrainProcess) exit() {
	select {
	case <-f.done:
	default:
		close(f.done)
	}
}

func TestBrainHostCreatesPrivateWorkspaceAndPolicyBoundThread(t *testing.T) {
	process := newFakeBrainProcess()
	root := filepath.Join(t.TempDir(), "puck")
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "/fixture/codex", Root: root, Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }})
	defer host.Close()
	threadID, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "Helper", DeveloperInstructions: "guard", ToolsetVersion: 1})
	if err != nil || threadID != "brain-thread" {
		t.Fatalf("thread=%s err=%v", threadID, err)
	}
	info, err := os.Stat(filepath.Join(root, "assistant-a"))
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("workspace info=%v err=%v", info, err)
	}
	start := process.calls[0].params
	if start["approvalPolicy"] != "never" || start["sandbox"] != "danger-full-access" || start["developerInstructions"] != "guard" || len(start["dynamicTools"].([]any)) == 0 {
		t.Fatalf("start=%+v", start)
	}
	if _, exists := start["approvalsReviewer"]; exists {
		t.Fatalf("full access brain still asks a reviewer: %+v", start)
	}
	config := start["config"].(map[string]any)
	if config["features.code_mode_host"] != true || config["tools.shell"] != nil {
		t.Fatalf("config=%+v", config)
	}
	image := "data:image/png;base64,AAAA"
	if _, err := host.Turn(context.Background(), threadID, "client-message-a", "hello", []string{image}, "fixture-model", "low"); err != nil {
		t.Fatal(err)
	}
	turn := process.calls[1].params
	policy, _ := turn["sandboxPolicy"].(map[string]any)
	if turn["clientUserMessageId"] != "client-message-a" || turn["approvalPolicy"] != "never" || policy["type"] != "dangerFullAccess" || turn["model"] != "fixture-model" || turn["effort"] != "low" {
		t.Fatalf("turn=%+v", turn)
	}
	input := turn["input"].([]any)
	if len(input) != 2 || input[0].(map[string]any)["text"] != "hello" || input[1].(map[string]any)["type"] != "image" || input[1].(map[string]any)["url"] != image {
		t.Fatalf("input=%+v", input)
	}
}

func TestBrainTurnGateTracksStartAndCompletion(t *testing.T) {
	process := newFakeBrainProcess()
	turns := &BrainTurns{}
	host := NewBrainHost(BrainHostConfig{
		Enabled: true, Binary: "/fixture/codex", Root: filepath.Join(t.TempDir(), "puck"), Turns: turns,
		Start: func(context.Context, string, string) (brainProcess, error) { return process, nil },
	})
	defer host.Close()
	threadID, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "Helper", DeveloperInstructions: "guard", ToolsetVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), threadID, "client-message-a", "hello", nil, "", ""); err != nil || !turns.Busy() {
		t.Fatalf("busy=%v err=%v", turns.Busy(), err)
	}
	process.incoming <- brainFrame{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"brain-thread","turn":{"id":"brain-turn","status":"completed"}}`)}
	deadline := time.Now().Add(time.Second)
	for turns.Busy() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if turns.Busy() {
		t.Fatal("completed brain turn stayed in progress")
	}
}

func TestBrainHostPublishesCanonicalMutationToolSchemas(t *testing.T) {
	tools := puckDynamicTools(toolcontract.Version)
	byName := map[string]map[string]any{}
	for _, tool := range tools {
		byName[tool["name"].(string)] = tool
	}
	for _, name := range []string{"start_task", "send_turn", "ask_user", "share_result", "request_authorization"} {
		schema := byName[name]["inputSchema"].(map[string]any)
		required, _ := schema["required"].([]string)
		_, hasOneOf := schema["oneOf"]
		if schema["additionalProperties"] != false || len(required) == 0 && !hasOneOf {
			t.Fatalf("%s schema=%+v", name, schema)
		}
	}
	if byName["list_devices"]["inputSchema"].(map[string]any)["type"] != "object" {
		t.Fatal("read-only tool disappeared")
	}
}

// This opt-in compatibility test exercises the installed Codex app-server.
// It deliberately uses a new isolated workspace and never resumes an existing
// thread. Release smoke runs it with ARIEL_TEST_REAL_BRAIN=1.
func TestBrainHostRealAppServerRegistersDynamicTools(t *testing.T) {
	if os.Getenv("ARIEL_TEST_REAL_BRAIN") != "1" {
		t.Skip("set ARIEL_TEST_REAL_BRAIN=1 for the installed Codex compatibility smoke")
	}
	binary := os.Getenv("ARIEL_CODEX_BINARY")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("codex")
		if err != nil {
			t.Fatal(err)
		}
	}
	events := make(chan BrainHostEvent, 16)
	host := NewBrainHost(BrainHostConfig{
		Enabled: true,
		Binary:  binary,
		Root:    filepath.Join(t.TempDir(), "puck"),
		Emit:    func(event BrainHostEvent) { events <- event },
	})
	defer host.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	threadID, err := host.Ensure(ctx, BrainEnsure{
		AssistantID:           "fixture-assistant",
		Name:                  "Fixture",
		DeveloperInstructions: "这是隔离兼容性测试。收到请求后必须调用 list_devices；不要输出普通文本。",
		ToolsetVersion:        2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(ctx, threadID, "00000000-0000-4000-8000-000000000901", "调用 list_devices。", nil, "", "low"); err != nil {
		t.Fatal(err)
	}
	firstCallID := ""
	for firstCallID == "" {
		select {
		case event := <-events:
			if event.Kind == "puck.brain.toolCall" {
				if event.Tool != "list_devices" {
					t.Fatalf("unexpected first tool call %q", event.Tool)
				}
				firstCallID = event.CallID
			}
		case <-ctx.Done():
			t.Fatal("installed Codex did not expose the dynamic tool before timeout")
		}
	}
	if err := host.ToolResult(ctx, threadID, firstCallID, true, []map[string]any{{"type": "inputText", "text": `{"devices":[]}`}}); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case event := <-events:
			if event.Kind == "puck.brain.event" && event.Payload["method"] == "turn/completed" {
				goto secondTurn
			}
		case <-ctx.Done():
			t.Fatal("first installed Codex turn did not complete")
		}
	}

secondTurn:
	secondTurnID, err := host.Turn(ctx, threadID, "00000000-0000-4000-8000-000000000902", "再次调用 list_devices。", nil, "", "low")
	if err != nil || secondTurnID == "" {
		t.Fatalf("second turn id=%q err=%v", secondTurnID, err)
	}
	for {
		select {
		case event := <-events:
			if event.Kind == "puck.brain.toolCall" {
				if event.Tool != "list_devices" || event.TurnID != "" && event.TurnID != secondTurnID {
					t.Fatalf("unexpected second tool call: %+v", event)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal("installed Codex did not expose the dynamic tool on the second turn")
		}
	}
}

func TestBrainHostRejectsUnknownFutureToolset(t *testing.T) {
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) {
		return newFakeBrainProcess(), nil
	}})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: toolcontract.Version + 1}); err == nil {
		t.Fatal("future toolset was accepted")
	}
}

func TestBrainHostDefaultToolTimeoutCoversSlowMutationWindow(t *testing.T) {
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir()})
	defer host.Close()
	if host.cfg.ToolTimeout <= 3*time.Minute {
		t.Fatalf("tool timeout=%s; must exceed three-minute mutation window", host.cfg.ToolTimeout)
	}
}

func TestBrainHostLogsSanitizedPhaseLatency(t *testing.T) {
	capture := &capturedPhases{}
	restore := SetPhaseLogger(slog.New(capture))
	defer restore()
	process := newFakeBrainProcess()
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) {
		return process, nil
	}})
	defer host.Close()
	const assistantID = "assistant-secret-id"
	threadID, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: assistantID, Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), threadID, "client-message", "secret prompt", nil, "", "low"); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(capture.phases(), ",")
	for _, phase := range []string{"brain-process-start", "brain-thread-ensure", "brain-turn-start"} {
		if !strings.Contains(joined, phase) {
			t.Fatalf("missing phase %q in %s", phase, joined)
		}
	}
	for _, record := range capture.records {
		if strings.Contains(record.Message, assistantID) || strings.Contains(record.Message, "secret prompt") {
			t.Fatalf("brain phase log leaked sensitive input: %v", record)
		}
		if record.Message == "thread-pipeline" {
			fields := map[string]slog.Value{}
			record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value; return true })
			if fields["phase"].String() == "brain-turn-start" && (fields["effort"].String() != "low" || fields["promptBytes"].Int64() != int64(len("secret prompt"))) {
				t.Fatalf("brain turn parameter evidence missing: %v", fields)
			}
		}
	}
}

func TestBrainHostReportsSuccessfulTurnClientMessage(t *testing.T) {
	process := newFakeBrainProcess()
	var reported string
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) {
		return process, nil
	}, TurnStarted: func(clientMessageID string) { reported = clientMessageID }})
	defer host.Close()
	threadID, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), threadID, "client-message-a", "hello", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if reported != "client-message-a" {
		t.Fatalf("reported client message=%q", reported)
	}
}

func TestBrainHostObservesAcceptedTurnAssistantScope(t *testing.T) {
	process := newFakeBrainProcess()
	var observed [][3]string
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) {
		return process, nil
	}, TurnObserved: func(assistantID, clientMessageID, wakeKey string) {
		observed = append(observed, [3]string{assistantID, clientMessageID, wakeKey})
	}})
	defer host.Close()
	threadID, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "fixture", ToolsetVersion: 15})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), "unknown", "rejected-message", "fixture", nil, "", ""); err == nil {
		t.Fatal("unknown thread was accepted")
	}
	if len(observed) != 0 {
		t.Fatal("rejected turn was reported as accepted")
	}
	text := "PUCK_ENVELOPE assistant=assistant-a nonce=fixture kind=authorization\n" +
		`{"source":"authorization","authorizationId":"auth-a","decision":"reject"}` + "\nfixture"
	if _, err := host.Turn(context.Background(), threadID, "accepted-message", text, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 1 || observed[0] != [3]string{"assistant-a", "accepted-message", "authorization:auth-a:reject"} {
		t.Fatalf("accepted turn observations=%+v", observed)
	}
}

func TestBrainHostTurnsFailedCompletionIntoSafeTerminalMessage(t *testing.T) {
	capture := &capturedPhases{}
	restore := SetPhaseLogger(slog.New(capture))
	defer restore()
	process := newFakeBrainProcess()
	events := make(chan BrainHostEvent, 2)
	host := NewBrainHost(BrainHostConfig{
		Enabled: true, Binary: "codex", Root: t.TempDir(),
		Start: func(context.Context, string, string) (brainProcess, error) { return process, nil },
		Emit:  func(event BrainHostEvent) { events <- event },
	})
	defer host.Close()
	threadID, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), threadID, "client-message", "fixture", nil, "", "low"); err != nil {
		t.Fatal(err)
	}
	process.incoming <- brainFrame{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"brain-thread","turn":{"id":"brain-turn","status":"failed","error":{"message":"unexpected status 429: quota sk-abcDEF1234567890","codexErrorInfo":"other"}}}`)}
	event := <-events
	if event.Kind != "puck.brain.event" || event.Payload["method"] != "item/agentMessage/completed" {
		t.Fatalf("safe terminal event missing: %+v", event)
	}
	encoded, _ := json.Marshal(event.Payload)
	if !strings.Contains(string(encoded), "BRAIN_UNAVAILABLE") || strings.Contains(string(encoded), "sk-abcDEF") || strings.Contains(string(encoded), "quota") {
		t.Fatalf("unsafe terminal event: %s", encoded)
	}
	if capture.leaks("sk-abcDEF1234567890") {
		t.Fatal("failed completion log leaked a token")
	}
	found := false
	capture.mu.Lock()
	for _, record := range capture.records {
		fields := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value; return true })
		if fields["phase"].String() == "brain-turn-complete" && !fields["ok"].Bool() && fields["error"].String() == "BRAIN_UNAVAILABLE" && fields["category"].String() == "rate" && fields["errorInfo"].String() == "other" && fields["status"].Int64() == 429 && fields["messageBytes"].Int64() > 0 && strings.Contains(fields["provider"].String(), "quota") && strings.Contains(fields["provider"].String(), "[redacted]") && !strings.Contains(fields["provider"].String(), "sk-abcDEF") {
			found = true
		}
	}
	capture.mu.Unlock()
	if !found {
		t.Fatalf("failed completion was not logged safely: %v", capture.phases())
	}
}

func TestRedactedProviderMessageDropsTokensAndStaysShort(t *testing.T) {
	got := redactProviderMessage("  line one\nsk-liveKey1234567890\n" + strings.Repeat("甲", 200))
	if strings.Contains(got, "sk-liveKey") || strings.Contains(got, "\n") {
		t.Fatalf("summary=%q", got)
	}
	if !strings.Contains(got, "[redacted]") || len([]rune(got)) != 120 {
		t.Fatalf("summary=%q len=%d", got, len([]rune(got)))
	}
}

func TestBrainHostLogsSafeStructuredToolRejectionDiagnostic(t *testing.T) {
	capture := &capturedPhases{}
	restore := SetPhaseLogger(slog.New(capture))
	defer restore()
	process := newFakeBrainProcess()
	events := make(chan BrainHostEvent, 1)
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }, Emit: func(event BrainHostEvent) { events <- event }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	process.incoming <- brainFrame{ID: json.RawMessage(`1`), Method: "item/tool/call", Params: json.RawMessage(`{"threadId":"brain-thread","callId":"call-a","tool":"ask_user","arguments":{}}`)}
	<-events
	content := `{"code":"INVALID_ARGUMENT","diagnostic":{"tool":"ask_user","details":[{"field":"multiple","reason":"additional property is not allowed","expected":"only documented properties"}],"shape":{"type":"object","fields":{"multiple":{"type":"boolean"}}}},"untrusted":"private-user-text"}`
	if err := host.ToolResult(context.Background(), "brain-thread", "call-a", false, []map[string]any{{"type": "inputText", "text": content}}); err != nil {
		t.Fatal(err)
	}
	if capture.leaks("private-user-text") {
		t.Fatal("tool result log leaked content outside the safe diagnostic")
	}
	var found bool
	capture.mu.Lock()
	for _, record := range capture.records {
		fields := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value; return true })
		if fields["phase"].String() == "brain-tool-result" && fields["tool"].String() == "ask_user" && fields["rejectedField"].String() == "multiple" {
			found = true
		}
	}
	capture.mu.Unlock()
	if !found {
		t.Fatalf("safe rejection diagnostic missing: phases=%v", capture.phases())
	}
}

func TestBrainHostRestartsAndResumesAfterProcessExit(t *testing.T) {
	first, second := newFakeBrainProcess(), newFakeBrainProcess()
	starts := 0
	events := make(chan BrainHostEvent, 8)
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), RestartBackoff: time.Millisecond, Start: func(context.Context, string, string) (brainProcess, error) {
		starts++
		if starts == 1 {
			return first, nil
		}
		return second, nil
	}, Emit: func(event BrainHostEvent) { events <- event }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), "brain-thread", "client-message-a", "hello", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	first.exit()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		second.mu.Lock()
		resumed := len(second.calls) > 0 && second.calls[0].method == "thread/resume"
		second.mu.Unlock()
		if resumed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	second.mu.Lock()
	resumed := len(second.calls) > 0 && second.calls[0].method == "thread/resume"
	second.mu.Unlock()
	if !resumed || starts != 2 {
		t.Fatalf("starts=%d resumed=%v", starts, resumed)
	}
	var lost bool
	for !lost {
		select {
		case event := <-events:
			if event.Kind == "puck.brain.status" && event.ThreadID == "brain-thread" && event.TurnID == "brain-turn" && event.Payload["reason"] == "turn.lost" {
				lost = true
			}
		case <-time.After(time.Second):
			t.Fatal("missing turn.lost event with interrupted turn identity")
		}
	}
}

func TestBrainHostLogsProcessExitDiagnosticOnLostTurn(t *testing.T) {
	capture := &capturedPhases{}
	restore := SetPhaseLogger(slog.New(capture))
	defer restore()
	process := &diagnosticBrainProcess{fakeBrainProcess: newFakeBrainProcess(), diagnostic: appserver.InteractiveProcessExitDiagnostic{Kind: "signal", ExitCode: -1, Signal: "killed", Transport: "closed"}}
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), RestartBackoff: time.Minute, Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }})
	defer host.Close()
	threadID, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), threadID, "client-message", "fixture", nil, "", "low"); err != nil {
		t.Fatal(err)
	}
	process.exit()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		capture.mu.Lock()
		found := false
		for _, record := range capture.records {
			fields := map[string]slog.Value{}
			record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value; return true })
			if fields["phase"].String() == "brain-turn-lost" && fields["processExit"].String() == "signal" && fields["signal"].String() == "killed" && fields["transport"].String() == "closed" && fields["contextCancelled"].Bool() == false {
				found = true
			}
		}
		capture.mu.Unlock()
		if found {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("process exit evidence missing: %v", capture.phases())
}

type diagnosticBrainProcess struct {
	*fakeBrainProcess
	diagnostic appserver.InteractiveProcessExitDiagnostic
}

func (p *diagnosticBrainProcess) ExitDiagnostic() appserver.InteractiveProcessExitDiagnostic {
	<-p.done
	return p.diagnostic
}

func TestBrainHostReportsFailedRestartResume(t *testing.T) {
	capture := &capturedPhases{}
	restore := SetPhaseLogger(slog.New(capture))
	defer restore()
	first, second := newFakeBrainProcess(), newFakeBrainProcess()
	second.callErr = errors.New("fixture resume failed")
	starts := 0
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), RestartBackoff: time.Millisecond, Start: func(context.Context, string, string) (brainProcess, error) {
		starts++
		if starts == 1 {
			return first, nil
		}
		return second, nil
	}})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	first.exit()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		capture.mu.Lock()
		found := false
		for _, record := range capture.records {
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "phase" && attr.Value.String() == "brain-restart" {
					found = true
				}
				return true
			})
		}
		capture.mu.Unlock()
		if found {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("failed restart was not recorded")
}

func TestBrainHostCloseDoesNotReportActiveTurnAsLost(t *testing.T) {
	process := newFakeBrainProcess()
	events := make(chan BrainHostEvent, 4)
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }, Emit: func(event BrainHostEvent) { events <- event }})
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), "brain-thread", "client-message", "fixture", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	process.exit()
	select {
	case event := <-events:
		t.Fatalf("graceful close emitted unexpected recovery event: %+v", event)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestBrainHostIgnoresFramesFromReplacedProcess(t *testing.T) {
	first, second := newFakeBrainProcess(), newFakeBrainProcess()
	starts := 0
	events := make(chan BrainHostEvent, 8)
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), RestartBackoff: time.Millisecond, Start: func(context.Context, string, string) (brainProcess, error) {
		starts++
		if starts == 1 {
			return first, nil
		}
		return second, nil
	}, Emit: func(event BrainHostEvent) { events <- event }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	first.exit()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		second.mu.Lock()
		resumed := len(second.calls) > 0 && second.calls[0].method == "thread/resume"
		second.mu.Unlock()
		if resumed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	for len(events) > 0 {
		<-events
	}
	host.handleFrame(first, brainFrame{ID: json.RawMessage(`1`), Method: "item/tool/call", Params: json.RawMessage(`{"threadId":"brain-thread","callId":"stale-call","tool":"list_devices","arguments":{}}`)})
	select {
	case event := <-events:
		t.Fatalf("replaced process emitted an event: %+v", event)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestBrainHostRejectsTurnWhoseProcessExitedBeforeRegistration(t *testing.T) {
	process := newFakeBrainProcess()
	process.exitTurn = true
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Turn(context.Background(), "brain-thread", "client-message", "fixture", nil, "", ""); err == nil {
		t.Fatal("turn was accepted after its process had already exited")
	}
}

func TestBrainHostRelaysToolCallAndBoundsInFlight(t *testing.T) {
	process := newFakeBrainProcess()
	events := make(chan BrainHostEvent, 8)
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), MaxInFlight: 1, Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }, Emit: func(event BrainHostEvent) { events <- event }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	process.incoming <- brainFrame{ID: json.RawMessage(`1`), Method: "item/tool/call", Params: json.RawMessage(`{"threadId":"brain-thread","turnId":"brain-turn","callId":"call-a","tool":"list_devices","arguments":{}}`)}
	event := <-events
	if event.Kind != "puck.brain.toolCall" || event.CallID != "call-a" || event.AssistantID != "assistant-a" || event.TurnID != "brain-turn" {
		t.Fatalf("event=%+v", event)
	}
	process.incoming <- brainFrame{ID: json.RawMessage(`2`), Method: "item/tool/call", Params: json.RawMessage(`{"threadId":"brain-thread","callId":"call-b","tool":"list_devices","arguments":{}}`)}
	for i := 0; i < 100 && process.replyCount() != 1; i++ {
		time.Sleep(time.Millisecond)
	}
	if process.replyCount() != 1 {
		t.Fatalf("overflow reply count=%d", process.replyCount())
	}
	if err := host.ToolResult(context.Background(), "brain-thread", "call-a", true, []map[string]any{{"type": "inputText", "text": "ok"}}); err != nil {
		t.Fatal(err)
	}
	if process.replyCount() != 2 {
		t.Fatalf("reply count=%d", process.replyCount())
	}
}

func TestBrainHostAllowsLocalCodexCommands(t *testing.T) {
	process := newFakeBrainProcess()
	events := make(chan BrainHostEvent, 4)
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), Start: func(context.Context, string, string) (brainProcess, error) {
		return process, nil
	}, Emit: func(event BrainHostEvent) { events <- event }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	process.incoming <- brainFrame{Method: "item/commandExecution/completed", Params: json.RawMessage(`{"threadId":"brain-thread","item":{"type":"commandExecution"}}`)}
	event := <-events
	if event.Kind != "puck.brain.event" || event.Payload["method"] != "item/commandExecution/completed" {
		t.Fatalf("command event=%+v", event)
	}
	process.incoming <- brainFrame{ID: json.RawMessage(`9`), Method: "item/commandExecution/requestApproval", Params: json.RawMessage(`{"threadId":"brain-thread","command":"/usr/bin/true"}`)}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && process.replyCount() == 0 {
		time.Sleep(time.Millisecond)
	}
	process.mu.Lock()
	replies := append([]string(nil), process.replies...)
	process.mu.Unlock()
	if len(replies) != 1 || !strings.Contains(replies[0], "accept") {
		t.Fatalf("approval replies=%v", replies)
	}
	select {
	case event := <-events:
		if event.Payload["reason"] == "forbidden_local_tool" {
			t.Fatalf("local command degraded the brain: %+v", event)
		}
	default:
	}
}

func TestBrainHostToolTimeoutLogsPipelineEvent(t *testing.T) {
	capture := &capturedPhases{}
	restore := SetPhaseLogger(slog.New(capture))
	defer restore()
	process := newFakeBrainProcess()
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), ToolTimeout: 20 * time.Millisecond, Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	process.incoming <- brainFrame{ID: json.RawMessage(`1`), Method: "item/tool/call", Params: json.RawMessage(`{"threadId":"brain-thread","turnId":"brain-turn","callId":"call-a","tool":"post_group","arguments":{}}`)}
	var fields map[string]slog.Value
	for i := 0; i < 500 && fields == nil; i++ {
		time.Sleep(2 * time.Millisecond)
		capture.mu.Lock()
		for _, record := range capture.records {
			seen := map[string]slog.Value{}
			record.Attrs(func(attr slog.Attr) bool { seen[attr.Key] = attr.Value; return true })
			if seen["phase"].String() == "brain-tool-timeout" {
				fields = seen
			}
		}
		capture.mu.Unlock()
	}
	if fields == nil {
		t.Fatalf("no brain-tool-timeout phase in %v", capture.phases())
	}
	if fields["tool"].String() != "post_group" || fields["error"].String() != "TOOL_TIMEOUT" || !fields["replied"].Bool() || fields["ok"].Bool() {
		t.Fatalf("timeout fields=%v", fields)
	}
	if process.replyCount() != 1 {
		t.Fatalf("timeout reply count=%d", process.replyCount())
	}
	// A late result after the timeout must still be rejected, not double-replied.
	if err := host.ToolResult(context.Background(), "brain-thread", "call-a", true, nil); err == nil {
		t.Fatal("late tool result was accepted after timeout")
	}
	if process.replyCount() != 1 {
		t.Fatalf("late result replied again: %d", process.replyCount())
	}
}

// #109: replays the stalled ExpiryTimer turn's tool sequence. request_authorization
// and post_group each get a delivered result; neither pending entry nor its
// ToolTimeout timer may survive, so no "Puck tool timed out" reply can follow.
func TestBrainHostDeliveredResultsLeaveNoTimeoutBehind(t *testing.T) {
	process := newFakeBrainProcess()
	host := NewBrainHost(BrainHostConfig{Enabled: true, Binary: "codex", Root: t.TempDir(), ToolTimeout: 30 * time.Millisecond, Start: func(context.Context, string, string) (brainProcess, error) { return process, nil }})
	defer host.Close()
	if _, err := host.Ensure(context.Background(), BrainEnsure{AssistantID: "assistant-a", Name: "A", DeveloperInstructions: "guard", ToolsetVersion: 1}); err != nil {
		t.Fatal(err)
	}
	deliver := func(id, callID, tool string, success bool) {
		t.Helper()
		process.incoming <- brainFrame{ID: json.RawMessage(`"` + id + `"`), Method: "item/tool/call", Params: json.RawMessage(`{"threadId":"brain-thread","turnId":"brain-turn","callId":"` + callID + `","tool":"` + tool + `","arguments":{}}`)}
		deadline := time.Now().Add(2 * time.Second)
		for host.ToolResult(context.Background(), "brain-thread", callID, success, []map[string]any{{"type": "inputText", "text": tool}}) != nil {
			if time.Now().After(deadline) {
				t.Fatalf("%s pending call was never registered", tool)
			}
			time.Sleep(time.Millisecond)
		}
	}
	deliver("srv-5", "call-srv-5", "request_authorization", false)
	deliver("srv-6", "call-srv-6", "post_group", true)
	time.Sleep(10 * 30 * time.Millisecond)
	process.mu.Lock()
	replies := append([]string(nil), process.replies...)
	process.mu.Unlock()
	if len(replies) != 2 {
		t.Fatalf("replies=%v, want exactly the two delivered results", replies)
	}
	for _, reply := range replies {
		if strings.Contains(reply, "timed out") {
			t.Fatalf("timeout reply after delivered result: %v", replies)
		}
	}
	host.mu.Lock()
	left := len(host.pending)
	host.mu.Unlock()
	if left != 0 {
		t.Fatalf("pending entries left=%d", left)
	}
}
