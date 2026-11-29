package main

import "github.com/wu8685/Ariel/internal/relay"

type p2ExecutionFault struct {
	assistantID, code string
	afterForward      bool
}

func (bridge *groupBridge) injectExecutionFault(assistantID, code string, afterForward bool) {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	bridge.executionFault = &p2ExecutionFault{assistantID: assistantID, code: code, afterForward: afterForward}
}

func (bridge *groupBridge) forwardExecutionFault(assistantID, method string, forward func() relay.PuckResponse) relay.PuckResponse {
	bridge.mu.Lock()
	fault := bridge.executionFault
	if fault != nil && fault.assistantID == assistantID && (method == "thread.bootstrap" || method == "turn.start") {
		bridge.executionFault = nil
	} else {
		fault = nil
	}
	bridge.mu.Unlock()
	if fault == nil {
		return forward()
	}
	if fault.afterForward {
		result := forward()
		if result.Outcome != "accepted" || result.Error != nil {
			return result
		}
		return relay.PuckResponse{Outcome: "unknown", Error: &relay.PuckError{Code: fault.code, Message: "isolated lost execution receipt"}}
	}
	return relay.PuckResponse{Outcome: "rejected", Error: &relay.PuckError{Code: fault.code, Message: "isolated pre-execution rejection"}}
}
