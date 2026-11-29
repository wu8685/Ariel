package main

import "encoding/json"

type p2ObservedToolResult struct {
	AssistantID, AuthorizationID, Code string
}

func (bridge *groupBridge) observeP2ToolResult(assistantID string, raw json.RawMessage) {
	var result struct {
		ContentItems []struct {
			Text string `json:"text"`
		} `json:"contentItems"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	for _, item := range result.ContentItems {
		var observed p2ExecutionObservation
		if json.Unmarshal([]byte(item.Text), &observed) == nil && observed.AuthorizationID != "" && observed.Code != "" {
			bridge.executionResults = append(bridge.executionResults, p2ObservedToolResult{AssistantID: assistantID, AuthorizationID: observed.AuthorizationID, Code: observed.Code})
		}
	}
}

func (bridge *groupBridge) observedP2Result(assistantID, authorizationID, code string) bool {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	for _, result := range bridge.executionResults {
		if result.AssistantID == assistantID && result.AuthorizationID == authorizationID && result.Code == code {
			return true
		}
	}
	return false
}
