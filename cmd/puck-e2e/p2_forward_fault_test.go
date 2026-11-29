package main

import (
	"testing"

	"github.com/wu8685/Ariel/internal/relay"
)

func TestP2ExecutionFaultIsScopedAndConsumedOnce(t *testing.T) {
	for _, test := range []struct {
		code         string
		afterForward bool
	}{
		{"DEVICE_OFFLINE", false},
		{"OUTCOME_UNKNOWN", true},
	} {
		t.Run(test.code, func(t *testing.T) {
			bridge := &groupBridge{}
			forwards := 0
			forward := func() relay.PuckResponse {
				forwards++
				return relay.PuckResponse{Outcome: "accepted", Data: map[string]any{"threadId": "fixture-thread", "turnId": "fixture-turn"}}
			}
			bridge.injectExecutionFault("fixture-bot", test.code, test.afterForward)
			bridge.forwardExecutionFault("other-bot", "thread.bootstrap", forward)
			bridge.forwardExecutionFault("fixture-bot", "puck.brain.turn.start", forward)
			result := bridge.forwardExecutionFault("fixture-bot", "thread.bootstrap", forward)
			expected := 2
			if test.afterForward {
				expected++
			}
			if forwards != expected || result.Error == nil || result.Error.Code != test.code || result.Outcome == "accepted" {
				t.Fatal("execution fault did not affect exactly the intended forward")
			}
			result = bridge.forwardExecutionFault("fixture-bot", "thread.bootstrap", forward)
			if forwards != expected+1 || result.Outcome != "accepted" || result.Error != nil {
				t.Fatal("one-shot fault affected the retry")
			}
		})
	}
}
