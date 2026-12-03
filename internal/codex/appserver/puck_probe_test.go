package appserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("ARIEL_PUCK_PROBE_CHILD") == "1" {
		servePuckProbeFake()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestPuckProbeRPCErrorClassSeparatesProtocolFromIPCAndLogin(t *testing.T) {
	if !errors.Is(puckProbeRPCError(-32601, "method not found"), ErrPuckProbeProtocol) {
		t.Fatal("missing method was not protocol incompatible")
	}
	if !errors.Is(puckProbeRPCError(-32602, "invalid params"), ErrPuckProbeProtocol) {
		t.Fatal("rejected params were not protocol incompatible")
	}
	if !errors.Is(puckProbeRPCError(-32000, "Desktop IPC unavailable"), ErrPuckProbeIPCUnavailable) {
		t.Fatal("Desktop IPC unavailable was classified as a version failure")
	}
	if !errors.Is(puckProbeRPCError(-32000, "connect unix socket: connection refused"), ErrPuckProbeIPCUnavailable) {
		t.Fatal("socket refusal was classified as a version failure")
	}
	protocol := puckProbeRPCError(-32000, "IPC protocol incompatible")
	if !errors.Is(protocol, ErrPuckProbeProtocol) || errors.Is(protocol, ErrPuckProbeIPCUnavailable) {
		t.Fatal("IPC protocol incompatible was treated as a transient outage")
	}
	login := puckProbeRPCError(-32000, "not logged in")
	if errors.Is(login, ErrPuckProbeProtocol) || errors.Is(login, ErrPuckProbeIPCUnavailable) {
		t.Fatal("login failure looked like a permanent protocol or IPC result")
	}
	rollout := puckProbeRPCError(-32600, "no rollout found for thread id probe-thread")
	if errors.Is(rollout, ErrPuckProbeProtocol) || errors.Is(rollout, ErrPuckProbeIPCUnavailable) {
		t.Fatal("no rollout found was cached as protocol incompatibility")
	}
}

func TestPuckProbeHandshakeStaysIsolatedAndDoesNotStartATurn(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.json")
	production := t.TempDir()
	if err := os.WriteFile(filepath.Join(production, "canary"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", production)
	t.Setenv("CODEX_HOME", production)
	t.Setenv("ARIEL_PUCK_PROBE_MODE", "ok")
	t.Setenv("ARIEL_PUCK_PROBE_REPORT", report)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ProbePuckBrainProtocol(ctx, writePuckProbeWrapper(t)); err != nil {
		t.Fatal(err)
	}
	got := readPuckProbeReport(t, report)
	if strings.Join(got.Args, "\n") != "app-server\n--listen\nstdio://" {
		t.Fatalf("probe args = %#v", got.Args)
	}
	methods := make([]string, 0, len(got.Calls))
	for _, call := range got.Calls {
		methods = append(methods, call.Method)
		if call.Method == "thread/resume" || call.Method == "turn/start" || call.Method == "turn/complete" || strings.Contains(call.Method, "turn") || call.Method == "features" {
			t.Fatalf("startup probe sent resume, a model turn, or feature discovery: %#v", got.Calls)
		}
	}
	if strings.Join(methods, ",") != "initialize,initialized,thread/start" {
		t.Fatalf("methods = %s", strings.Join(methods, ","))
	}
	start := got.Calls[2].Params
	if start["ephemeral"] != false || start["approvalPolicy"] != "never" || start["sandbox"] != "danger-full-access" {
		t.Fatalf("thread/start params = %#v", start)
	}
	for _, key := range []string{"model", "input", "dynamicTools", "clientUserMessageId", "config"} {
		if _, ok := start[key]; ok {
			t.Fatalf("thread/start included %s", key)
		}
	}
	if got.Home == "" || got.Home == production || got.CodexHome == "" || got.CodexHome == production {
		t.Fatalf("probe reused the caller home: %#v", got)
	}
	if strings.HasPrefix(got.Home, production+string(os.PathSeparator)) || strings.HasPrefix(got.CodexHome, production+string(os.PathSeparator)) {
		t.Fatalf("probe home is inside the caller Codex directory: %#v", got)
	}
	if _, err := os.Stat(got.CodexHome); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("probe Codex home was left behind", err)
	}
	entries, err := os.ReadDir(production)
	if err != nil || len(entries) != 1 || entries[0].Name() != "canary" {
		t.Fatalf("caller Codex directory changed: %v %v", entries, err)
	}
}

func TestPuckProbeIgnoresBannersAndEmptyUndecodedResult(t *testing.T) {
	for _, mode := range []string{"banner", "null-init"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("ARIEL_PUCK_PROBE_MODE", mode)
			t.Setenv("ARIEL_PUCK_PROBE_REPORT", filepath.Join(t.TempDir(), "report.json"))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := ProbePuckBrainProtocol(ctx, writePuckProbeWrapper(t)); err != nil {
				t.Fatalf("mode %s was cached as a protocol failure: %v", mode, err)
			}
		})
	}
	t.Run("no-rollout", func(t *testing.T) {
		t.Setenv("ARIEL_PUCK_PROBE_MODE", "no-rollout")
		t.Setenv("ARIEL_PUCK_PROBE_REPORT", filepath.Join(t.TempDir(), "report.json"))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := ProbePuckBrainProtocol(ctx, writePuckProbeWrapper(t))
		if err == nil || errors.Is(err, ErrPuckProbeProtocol) {
			t.Fatalf("no rollout found err = %v", err)
		}
	})
	t.Run("null-start", func(t *testing.T) {
		t.Setenv("ARIEL_PUCK_PROBE_MODE", "null-start")
		t.Setenv("ARIEL_PUCK_PROBE_REPORT", filepath.Join(t.TempDir(), "report.json"))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := ProbePuckBrainProtocol(ctx, writePuckProbeWrapper(t)); !errors.Is(err, ErrPuckProbeProtocol) {
			t.Fatalf("decoded thread/start with a null result err = %v", err)
		}
	})
}

func TestPuckProbeEnvDoesNotPointAtProductionCodexOrDesktopIPC(t *testing.T) {
	report := filepath.Join(t.TempDir(), "report.json")
	production := t.TempDir()
	if err := os.WriteFile(filepath.Join(production, "canary"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", production)
	t.Setenv("CODEX_HOME", production)
	t.Setenv("ARIEL_IPC_SOCKET", filepath.Join(production, "ipc.sock"))
	t.Setenv("CODEX_APP_TOOLS_PIPE_PATH", filepath.Join(production, "app-tools.pipe"))
	t.Setenv("XDG_CONFIG_HOME", production)
	t.Setenv("TMPDIR", production)
	t.Setenv("CODEX_LOG_DIR", filepath.Join(production, "logs"))
	t.Setenv("ARIEL_PUCK_PROBE_MODE", "ok")
	t.Setenv("ARIEL_PUCK_PROBE_REPORT", report)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ProbePuckBrainProtocol(ctx, writePuckProbeWrapper(t)); err != nil {
		t.Fatal(err)
	}
	got := readPuckProbeReport(t, report)
	for _, key := range []string{"ARIEL_IPC_SOCKET", "CODEX_APP_TOOLS_PIPE_PATH", "CODEX_LOG_DIR"} {
		if _, ok := got.Env[key]; ok {
			t.Fatalf("probe kept %s=%s", key, got.Env[key])
		}
	}
	for _, key := range []string{"HOME", "CODEX_HOME", "TMPDIR", "XDG_CONFIG_HOME"} {
		if got.Env[key] == "" || got.Env[key] == production || strings.HasPrefix(got.Env[key], production+string(os.PathSeparator)) {
			t.Fatalf("%s still points at production Codex: %s", key, got.Env[key])
		}
	}
	if got.Env["PATH"] == "" {
		t.Fatal("probe dropped PATH")
	}
	for key, value := range got.Env {
		if strings.Contains(value, production) || strings.Contains(value, "ipc.sock") {
			t.Fatalf("probe env %s leaks production state: %s", key, value)
		}
	}
	entries, err := os.ReadDir(production)
	if err != nil || len(entries) != 1 || entries[0].Name() != "canary" {
		t.Fatalf("caller Codex directory changed: %v %v", entries, err)
	}
}

func TestPuckProbeClassifiesProtocolIPCAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want error
	}{
		{"protocol", ErrPuckProbeProtocol},
		{"ipc", ErrPuckProbeIPCUnavailable},
		{"cwd-mismatch", ErrPuckProbeProtocol},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("ARIEL_PUCK_PROBE_MODE", tc.mode)
			t.Setenv("ARIEL_PUCK_PROBE_REPORT", filepath.Join(t.TempDir(), "report.json"))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := ProbePuckBrainProtocol(ctx, writePuckProbeWrapper(t))
			if !errors.Is(err, tc.want) {
				t.Fatalf("mode %s err = %v", tc.mode, err)
			}
		})
	}
	t.Run("hang", func(t *testing.T) {
		t.Setenv("ARIEL_PUCK_PROBE_MODE", "hang")
		t.Setenv("ARIEL_PUCK_PROBE_REPORT", filepath.Join(t.TempDir(), "report.json"))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		started := time.Now()
		err := ProbePuckBrainProtocol(ctx, writePuckProbeWrapper(t))
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 8*time.Second {
			t.Fatalf("hang err=%v elapsed=%s", err, time.Since(started))
		}
	})
}

type puckProbeReport struct {
	Home      string
	CodexHome string
	Args      []string
	Env       map[string]string
	Calls     []struct {
		Method string
		Params map[string]any
	}
}

func readPuckProbeReport(t *testing.T, path string) puckProbeReport {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got puckProbeReport
	if json.Unmarshal(body, &got) != nil {
		t.Fatalf("report %s", body)
	}
	return got
}

func writePuckProbeWrapper(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ARIEL_PUCK_PROBE_ARGS_FILE", filepath.Join(dir, "args"))
	t.Setenv("ARIEL_PUCK_PROBE_BIN", os.Args[0])
	script := filepath.Join(dir, "codex")
	body := "#!/bin/sh\nset -eu\nprintf '%s\\n' \"$@\" > \"$ARIEL_PUCK_PROBE_ARGS_FILE\"\nexport ARIEL_PUCK_PROBE_CHILD=1\nexec \"$ARIEL_PUCK_PROBE_BIN\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

func servePuckProbeFake() {
	reportPath := os.Getenv("ARIEL_PUCK_PROBE_REPORT")
	mode := os.Getenv("ARIEL_PUCK_PROBE_MODE")
	argsText, _ := os.ReadFile(os.Getenv("ARIEL_PUCK_PROBE_ARGS_FILE"))
	args := strings.Split(strings.TrimRight(string(argsText), "\n"), "\n")
	if len(argsText) == 0 {
		args = nil
	}
	type call struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	env := map[string]string{}
	for _, value := range os.Environ() {
		key, raw, ok := strings.Cut(value, "=")
		if ok {
			env[key] = raw
		}
	}
	report := struct {
		Home      string            `json:"home"`
		CodexHome string            `json:"codexHome"`
		Args      []string          `json:"args"`
		Env       map[string]string `json:"env"`
		Calls     []call            `json:"calls"`
	}{Home: os.Getenv("HOME"), CodexHome: os.Getenv("CODEX_HOME"), Args: args, Env: env}
	write := func() {
		body, _ := json.Marshal(report)
		_ = os.WriteFile(reportPath, body, 0o600)
	}
	write()
	if mode == "hang" {
		select {}
	}
	out := bufio.NewWriter(os.Stdout)
	reply := func(id json.RawMessage, result any, rpcErr any) {
		if mode == "banner" {
			_, _ = out.WriteString("codex app-server: ready\n")
		}
		message := map[string]any{"id": id}
		if rpcErr != nil {
			message["error"] = rpcErr
		} else {
			message["result"] = result
		}
		body, _ := json.Marshal(message)
		_, _ = out.Write(append(body, '\n'))
		_ = out.Flush()
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &message) != nil {
			continue
		}
		report.Calls = append(report.Calls, call{Method: message.Method, Params: message.Params})
		write()
		if message.Method == "turn/start" || message.Method == "turn/complete" {
			os.Exit(2)
		}
		switch mode {
		case "ipc":
			if message.Method == "initialize" {
				reply(message.ID, nil, map[string]any{"code": -32000, "message": "Desktop IPC unavailable"})
				continue
			}
		case "protocol":
			if message.Method == "thread/start" {
				reply(message.ID, nil, map[string]any{"code": -32601, "message": "method not found"})
				continue
			}
		case "no-rollout":
			if message.Method == "thread/start" {
				reply(message.ID, nil, map[string]any{"code": -32600, "message": "no rollout found for thread id probe-thread"})
				continue
			}
		case "cwd-mismatch":
			if message.Method == "thread/start" {
				reply(message.ID, map[string]any{"thread": map[string]any{"id": "probe-thread", "cwd": "other"}}, nil)
				continue
			}
		}
		switch message.Method {
		case "initialize":
			if mode == "null-init" {
				reply(message.ID, nil, nil)
				continue
			}
			reply(message.ID, map[string]any{}, nil)
		case "initialized":
		case "thread/start":
			if mode == "null-start" {
				reply(message.ID, nil, nil)
				continue
			}
			cwd, _ := message.Params["cwd"].(string)
			reply(message.ID, map[string]any{"thread": map[string]any{"id": "probe-thread", "cwd": cwd}}, nil)
		default:
			reply(message.ID, nil, map[string]any{"code": -32601, "message": "method not found"})
		}
	}
	write()
}
