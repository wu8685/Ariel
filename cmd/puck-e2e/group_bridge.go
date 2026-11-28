package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/wu8685/Ariel/internal/relay"
)

type groupTrace struct {
	assistant, message, wake, turn string
	group, queue                   bool
}

type resultGate struct {
	assistant string
	posted    bool
	reached   chan struct{}
	release   chan struct{}
	once      sync.Once
}

func (gate *resultGate) open() { gate.once.Do(func() { close(gate.release) }) }

type groupBridge struct {
	*relay.PuckBridge
	mu           sync.Mutex
	starts       []groupTrace
	interrupts   map[string]int
	busy         map[string]string
	gate         *resultGate
	events       chan relay.BrainEvent
	cancel       context.CancelFunc
	turnObserver func(string, string, string)
}

func observeGroupBridge(ctx context.Context, base *relay.PuckBridge) *groupBridge {
	ctx, cancel := context.WithCancel(ctx)
	bridge := &groupBridge{PuckBridge: base, interrupts: map[string]int{}, busy: map[string]string{}, events: make(chan relay.BrainEvent, 128), cancel: cancel}
	go func() {
		defer close(bridge.events)
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-base.BrainEvents():
				if !ok {
					return
				}
				if event.Name == "puck.brain.toolCall" {
					var call struct {
						Tool      string
						Arguments map[string]json.RawMessage
					}
					if json.Unmarshal(event.Payload, &call) == nil && call.Tool == "post_group" {
						var output string
						_ = json.Unmarshal(call.Arguments["output"], &output)
						switch output {
						case "none", "commit", "pr_state", "verdict":
						default:
							output = "omitted-or-invalid"
						}
						fmt.Fprintf(os.Stderr, "0152 post_group output=%s fields=%d\n", output, len(call.Arguments))
					}
				}
				var envelope struct {
					Kind    string `json:"kind"`
					Payload struct {
						Method string `json:"method"`
						Params struct {
							TurnID string `json:"turnId"`
							Turn   struct {
								ID string `json:"id"`
							} `json:"turn"`
						} `json:"params"`
					} `json:"payload"`
				}
				_ = json.Unmarshal(event.Payload, &envelope)
				if envelope.Kind == "turn/completed" || envelope.Payload.Method == "turn/completed" {
					turn := envelope.Payload.Params.TurnID
					if turn == "" {
						turn = envelope.Payload.Params.Turn.ID
					}
					bridge.mu.Lock()
					if bridge.busy[event.AssistantID] == turn {
						delete(bridge.busy, event.AssistantID)
					}
					bridge.mu.Unlock()
				}
				select {
				case bridge.events <- event:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return bridge
}

func (bridge *groupBridge) BrainEvents() <-chan relay.BrainEvent { return bridge.events }

func (bridge *groupBridge) Forward(ctx context.Context, origin relay.Origin, device, method string, raw json.RawMessage) relay.PuckResponse {
	if method == "puck.brain.turn.start" && bridge.turnObserver != nil {
		var request struct {
			AssistantID     string `json:"assistantId"`
			ClientMessageID string `json:"clientMessageId"`
			Text            string `json:"text"`
		}
		if json.Unmarshal(raw, &request) == nil {
			bridge.turnObserver(request.AssistantID, request.ClientMessageID, authorizationWakeKey(request.Text))
		}
	}
	if method == "puck.brain.toolResult" {
		var result struct {
			ContentItems []struct {
				Text string `json:"text"`
			} `json:"contentItems"`
		}
		_ = json.Unmarshal(raw, &result)
		posted := false
		for _, item := range result.ContentItems {
			var value struct {
				Data struct {
					Posted bool `json:"posted"`
				} `json:"data"`
			}
			_ = json.Unmarshal([]byte(item.Text), &value)
			posted = posted || value.Data.Posted
		}
		bridge.mu.Lock()
		gate := bridge.gate
		if gate != nil && gate.assistant == origin.AssistantID && gate.posted == posted {
			bridge.gate = nil
			close(gate.reached)
		} else {
			gate = nil
		}
		bridge.mu.Unlock()
		if gate != nil {
			select {
			case <-gate.release:
			case <-ctx.Done():
			}
		}
	}
	result := bridge.PuckBridge.Forward(ctx, origin, device, method, raw)
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if method == "puck.brain.turn.interrupt" && result.Error == nil {
		bridge.interrupts[origin.AssistantID]++
	}
	if method == "puck.brain.turn.start" && result.Outcome == "accepted" && result.Error == nil {
		var params struct{ Text, ClientMessageID string }
		_ = json.Unmarshal(raw, &params)
		trace := groupTrace{assistant: origin.AssistantID, group: strings.Contains(params.Text, "kind=group_mention")}
		trace.queue = strings.Contains(params.Text, "kind=bot_queue")
		trace.turn, _ = result.Data["turnId"].(string)
		trace.message = params.ClientMessageID
		for _, line := range strings.Split(params.Text, "\n") {
			if value, ok := strings.CutPrefix(line, "messageId="); ok {
				trace.message = value
			}
			if value, ok := strings.CutPrefix(line, "wakeId="); ok {
				trace.wake = value
			}
			if value, ok := strings.CutPrefix(line, "unassigned inbox messageId="); ok {
				trace.message = value
			}
		}
		bridge.starts = append(bridge.starts, trace)
		bridge.busy[origin.AssistantID] = trace.turn
	}
	return result
}

func authorizationWakeKey(text string) string {
	var envelope struct {
		Source          string `json:"source"`
		AuthorizationID string `json:"authorizationId"`
		Decision        string `json:"decision"`
	}
	for _, line := range strings.Split(text, "\n") {
		if json.Unmarshal([]byte(line), &envelope) == nil && envelope.Source == "authorization" && envelope.AuthorizationID != "" {
			return "authorization:" + envelope.AuthorizationID + ":" + envelope.Decision
		}
	}
	return ""
}

func (bridge *groupBridge) block(assistant string, posted bool) *resultGate {
	gate := &resultGate{assistant: assistant, posted: posted, reached: make(chan struct{}), release: make(chan struct{})}
	bridge.mu.Lock()
	bridge.gate = gate
	bridge.mu.Unlock()
	return gate
}

func (bridge *groupBridge) count(assistant, message string) int {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	count := 0
	for _, trace := range bridge.starts {
		if trace.assistant == assistant && trace.group && (message == "" || trace.message == message) {
			count++
		}
	}
	return count
}

func (bridge *groupBridge) idle(assistants ...string) bool {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	for _, assistant := range assistants {
		if bridge.busy[assistant] != "" {
			return false
		}
	}
	return true
}
