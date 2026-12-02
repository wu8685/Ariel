package appserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const puckProbeLineLimit = 1 << 20

// ErrPuckProbeProtocol means the Codex app-server handshake, thread create, or
// thread resume shape cannot host a Puck brain. Callers may remember it by
// version pair. Login failures and transport loss are not this error.
var ErrPuckProbeProtocol = errors.New("puck brain protocol incompatible")

// ErrPuckProbeIPCUnavailable means Desktop IPC could not be reached. It is not
// evidence that the version pair is incompatible.
var ErrPuckProbeIPCUnavailable = errors.New("desktop IPC unavailable")

// ProbePuckBrainProtocol starts the selected Codex binary in a throwaway home
// and checks the credential-free brain handshake: app-server initialize,
// thread/start, and thread/resume. It does not send turn/start or wait for
// turn/completed, and it does not declare the Puck tool catalog.
func ProbePuckBrainProtocol(ctx context.Context, binary string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(binary) == "" {
		return errors.New("codex binary unavailable")
	}
	root, err := os.MkdirTemp("", "ariel-puck-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	home := root + "/home"
	codexHome := root + "/codex-home"
	workspace := root + "/workspace"
	for _, dir := range []string{home, codexHome, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, binary, "app-server", "--listen", "stdio://")
	cmd.Dir = workspace
	cmd.Env = isolatedPuckProbeEnv(home, codexHome)
	cmd.Stderr = io.Discard
	client, err := startPuckProbe(ctx, cmd)
	if err != nil {
		return err
	}
	defer client.close()
	if err := client.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "ariel_probe", "title": "Ariel compatibility probe", "version": "0.1.0"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}, nil); err != nil {
		return err
	}
	if err := client.notify(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		return err
	}
	var started struct {
		Thread struct {
			ID  string `json:"id"`
			CWD string `json:"cwd"`
		} `json:"thread"`
	}
	if err := client.call(ctx, "thread/start", map[string]any{
		"cwd": workspace, "ephemeral": false, "serviceName": "ariel-puck-probe",
		"threadSource": "chatgpt_hidden", "developerInstructions": "Ariel isolated protocol probe. Do not run a turn.",
		"approvalPolicy": "never", "sandbox": "danger-full-access",
	}, &started); err != nil {
		return err
	}
	if started.Thread.ID == "" || started.Thread.CWD != workspace {
		return ErrPuckProbeProtocol
	}
	return client.call(ctx, "thread/resume", map[string]any{
		"threadId": started.Thread.ID, "cwd": workspace, "approvalPolicy": "never", "sandbox": "danger-full-access",
	}, nil)
}

func isolatedPuckProbeEnv(home, codexHome string) []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, value := range os.Environ() {
		if !utf8.ValidString(value) {
			continue
		}
		key, _, ok := strings.Cut(value, "=")
		if !ok || key == "HOME" || key == "CODEX_HOME" {
			continue
		}
		env = append(env, value)
	}
	return append(env, "HOME="+home, "CODEX_HOME="+codexHome)
}

func puckProbeIPCUnavailable(message string) bool {
	text := strings.ToLower(message)
	if strings.Contains(text, "protocol incompatible") {
		return false
	}
	if strings.Contains(text, "ipc") && (strings.Contains(text, "unavailable") || strings.Contains(text, "not available") || strings.Contains(text, "connection refused") || strings.Contains(text, "no such file") || strings.Contains(text, "connect")) {
		return true
	}
	return strings.Contains(text, "connection refused") && (strings.Contains(text, "socket") || strings.Contains(text, "ipc"))
}

func puckProbeRPCError(code int, message string) error {
	if puckProbeIPCUnavailable(message) {
		return ErrPuckProbeIPCUnavailable
	}
	switch code {
	case -32600, -32601, -32602:
		return ErrPuckProbeProtocol
	default:
		if strings.Contains(strings.ToLower(message), "protocol incompatible") {
			return ErrPuckProbeProtocol
		}
		return errors.New("codex app-server request failed")
	}
}

type puckProbeMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type puckProbeLine struct {
	msg puckProbeMessage
	err error
}

type puckProbeClient struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan puckProbeLine
	quit  chan struct{}
	next  int
}

func startPuckProbe(ctx context.Context, cmd *exec.Cmd) (*puckProbeClient, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := startCommand(cmd); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, errors.New("failed to start configured Codex binary")
	}
	client := &puckProbeClient{cmd: cmd, stdin: stdin, lines: make(chan puckProbeLine), quit: make(chan struct{})}
	go client.read(stdout)
	if ctx.Err() != nil {
		client.close()
		return nil, ctx.Err()
	}
	return client, nil
}

func (c *puckProbeClient) read(stdout io.Reader) {
	defer close(c.lines)
	reader := bufio.NewReaderSize(stdout, 32<<10)
	for {
		line, err := reader.ReadBytes('\n')
		if len(bytesTrimSpace(line)) > 0 {
			item := puckProbeLine{}
			if len(line) > puckProbeLineLimit || !utf8.Valid(line) || json.Unmarshal(bytesTrimSpace(line), &item.msg) != nil {
				item.err = ErrPuckProbeProtocol
			}
			select {
			case c.lines <- item:
			case <-c.quit:
				return
			}
			if item.err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func bytesTrimSpace(line []byte) []byte {
	return []byte(strings.TrimSpace(string(line)))
}

func (c *puckProbeClient) write(message any) error {
	body, err := json.Marshal(message)
	if err != nil {
		return ErrPuckProbeProtocol
	}
	body = append(body, '\n')
	for len(body) > 0 {
		n, err := c.stdin.Write(body)
		if err != nil || n <= 0 {
			return errors.New("codex app-server closed")
		}
		body = body[n:]
	}
	return nil
}

func (c *puckProbeClient) notify(message any) error { return c.write(message) }

func (c *puckProbeClient) call(ctx context.Context, method string, params any, dest any) error {
	c.next++
	id := c.next
	if err := c.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		msg, err := c.nextMessage(ctx)
		if err != nil {
			return err
		}
		if msg.Method != "" || puckProbeID(msg.ID) != strconv.Itoa(id) {
			continue
		}
		if msg.Error != nil {
			return puckProbeRPCError(msg.Error.Code, msg.Error.Message)
		}
		if len(msg.Result) == 0 || string(msg.Result) == "null" {
			return ErrPuckProbeProtocol
		}
		if dest != nil && json.Unmarshal(msg.Result, dest) != nil {
			return ErrPuckProbeProtocol
		}
		return nil
	}
}

func (c *puckProbeClient) nextMessage(ctx context.Context) (puckProbeMessage, error) {
	select {
	case <-ctx.Done():
		return puckProbeMessage{}, ctx.Err()
	case line, ok := <-c.lines:
		if ctx.Err() != nil {
			return puckProbeMessage{}, ctx.Err()
		}
		if !ok {
			return puckProbeMessage{}, errors.New("codex app-server closed")
		}
		if line.err != nil {
			return puckProbeMessage{}, line.err
		}
		return line.msg, nil
	}
}

func puckProbeID(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return ""
	}
	return strings.Trim(text, `"`)
}

func (c *puckProbeClient) close() {
	select {
	case <-c.quit:
	default:
		close(c.quit)
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.cmd == nil || c.cmd.Process == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = c.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		killCommand(c.cmd)
		<-done
	}
}
