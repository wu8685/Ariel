package main

import (
	"errors"
	"testing"
)

func Test0152RestartChainChecksDetectEveryFieldChange(t *testing.T) {
	before := map[string]restartChainState{
		"fixture": {ChainKey: "fixture", HopCount: 6, IdleHops: 2, Status: "stopped", LastMessageID: "last-post"},
	}
	for _, field := range []string{"unchanged", "chain-key", "hop-count", "idle-hops", "status", "last-message-id", "missing", "extra", "read-error"} {
		t.Run(field, func(t *testing.T) {
			state := before["fixture"]
			var readErr error
			switch field {
			case "chain-key":
				state.ChainKey = "different-chain"
			case "hop-count":
				state.HopCount = 0
			case "idle-hops":
				state.IdleHops = 0
			case "status":
				state.Status = "active"
			case "last-message-id":
				state.LastMessageID = "different-post"
			case "read-error":
				readErr = errors.New("fixture read failed")
			}
			after := map[string]restartChainState{state.ChainKey: state}
			if field == "missing" {
				delete(after, "fixture")
			}
			if field == "extra" {
				after["extra"] = state
			}
			checks := check0152RestartChains("restart", before, after, readErr)
			result := passResult("0152-G", "restart", checks)
			if (result.Status == "pass") != (field == "unchanged") {
				t.Fatalf("%s mutation was not classified correctly", field)
			}
			if field != "unchanged" && field != "missing" && field != "extra" && field != "read-error" {
				found := false
				for _, check := range checks {
					if check.Name == "restart-"+field {
						found = true
						if check.Pass {
							t.Fatalf("field check %s accepted a changed value", field)
						}
					}
				}
				if !found {
					t.Fatalf("missing individual check for %s", field)
				}
			}
		})
	}
}
