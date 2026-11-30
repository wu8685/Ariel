package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/wu8685/Ariel/cmd/puck-e2e/tracelog"
)

type client struct {
	conn   *websocket.Conn
	url    string
	origin string
	pin    string
	seq    int
}

func dialOwner(ctx context.Context, url, origin, pin string) (*client, error) {
	header := http.Header{"Origin": []string{origin}}
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return nil, err
	}
	owner := &client{conn: conn, url: url, origin: origin, pin: pin}
	if err := wsjson.Write(ctx, conn, map[string]any{"type": "hello", "v": 1, "role": "web", "token": pin}); err != nil {
		conn.CloseNow()
		return nil, err
	}
	hello, err := owner.read(ctx, "")
	if err != nil {
		conn.CloseNow()
		return nil, err
	}
	if hello["type"] != "hello.ok" {
		conn.CloseNow()
		return nil, fmt.Errorf("owner hello rejected")
	}
	return owner, nil
}

func (c *client) Close() {
	if c != nil && c.conn != nil {
		c.conn.CloseNow()
	}
}

func (c *client) reconnect(ctx context.Context) error {
	if c == nil || c.url == "" {
		return fmt.Errorf("owner websocket is not connected")
	}
	next, err := dialOwner(ctx, c.url, c.origin, c.pin)
	if err != nil {
		return err
	}
	if c.conn != nil {
		c.conn.CloseNow()
	}
	c.conn = next.conn
	c.seq = next.seq
	return nil
}

func (c *client) call(ctx context.Context, method, deviceID string, params any, timeout time.Duration) (map[string]any, error) {
	response, err := c.callOnce(ctx, method, deviceID, params, timeout)
	if err == nil || !transportError(err) {
		return response, err
	}
	if reconnectErr := c.reconnect(ctx); reconnectErr != nil {
		return nil, err
	}
	return c.callOnce(ctx, method, deviceID, params, timeout)
}

func transportError(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return strings.Contains(text, "closed network connection") || strings.Contains(text, "broken pipe") || strings.Contains(text, "use of closed") || strings.Contains(text, "connection reset") || strings.Contains(text, "websocket: close")
}

func (c *client) callOnce(ctx context.Context, method, deviceID string, params any, timeout time.Duration) (response map[string]any, err error) {
	c.seq++
	requestID := fmt.Sprintf("00000000-0000-4000-8000-%012d", c.seq)
	// #109: every harness RPC gets start/end lines, including how long the
	// websocket write itself took (it is not covered by the call timeout).
	writeStarted := time.Now()
	var writeMs int64 = -1
	done := tracelog.Step("harness", "rpc:"+method, map[string]any{"requestSeq": c.seq, "timeoutMs": timeout.Milliseconds()})
	defer func() {
		extra := map[string]any{"writeMs": writeMs, "outcome": outcomeCode(response)}
		if err != nil {
			extra["error"] = err.Error()
		}
		done(err == nil, extra)
	}()
	if err := wsjson.Write(ctx, c.conn, map[string]any{
		"type": "request", "v": 1, "requestId": requestID, "deviceId": deviceID, "method": method, "params": params,
	}); err != nil {
		writeMs = time.Since(writeStarted).Milliseconds()
		return nil, err
	}
	writeMs = time.Since(writeStarted).Milliseconds()
	callCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	response, err = c.read(callCtx, requestID)
	if err != nil && callCtx.Err() != nil && ctx.Err() == nil {
		c.conn.CloseNow()
		return nil, callCtx.Err()
	}
	return response, err
}

func (c *client) read(ctx context.Context, requestID string) (map[string]any, error) {
	for {
		var value map[string]any
		if err := wsjson.Read(ctx, c.conn, &value); err != nil {
			return nil, err
		}
		if requestID == "" && value["type"] == "hello.ok" {
			return value, nil
		}
		if requestID != "" && value["requestId"] == requestID {
			return value, nil
		}
	}
}

func dataOf(response map[string]any) map[string]any {
	data, _ := response["data"].(map[string]any)
	if data == nil {
		return map[string]any{}
	}
	return data
}

func outcomeCode(response map[string]any) string {
	if response["outcome"] == "accepted" {
		return "accepted"
	}
	problem, _ := response["error"].(map[string]any)
	code, _ := problem["code"].(string)
	if code == "" {
		code = "rejected"
	}
	return code
}

func outcomeDetail(response map[string]any) string {
	code := outcomeCode(response)
	problem, _ := response["error"].(map[string]any)
	message, _ := problem["message"].(string)
	message = strings.TrimSpace(message)
	if message == "" || message == code {
		return code
	}
	if len(message) > 180 {
		message = message[:180]
	}
	return code + ": " + message
}

func callDetail(err error, response map[string]any) string {
	if err != nil {
		return "request-failed: " + err.Error()
	}
	return outcomeDetail(response)
}

func newID() string {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

func messagesOf(response map[string]any) []map[string]any {
	raw, _ := json.Marshal(dataOf(response)["messages"])
	var messages []map[string]any
	_ = json.Unmarshal(raw, &messages)
	return messages
}
