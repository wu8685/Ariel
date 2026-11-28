package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func Test0152QABudgetScriptOffersExtraHopWithRotatingKeys(t *testing.T) {
	fixture := relayFixture{group: "fixture-group-00000000-0000-4000-8000-000000000152", first: "fixture-first-00000000-0000-4000-8000-000000000152", second: "fixture-second-00000000-0000-4000-8000-000000000152"}
	for _, output := range []string{"none", "verdict"} {
		limit := 6
		if output == "none" {
			limit = 2
		}
		script := groupBudgetScript(fixture, output, limit)
		for hop := 1; hop <= limit+1; hop++ {
			_, encoded, found := strings.Cut(script, "\n0152_ACTION ")
			encoded, _, _ = strings.Cut(encoded, "\n")
			var action struct {
				Mode, GroupID, Text, ChainKey, Output string
			}
			if !found || json.Unmarshal([]byte(encoded), &action) != nil {
				t.Fatalf("hop=%d malformed action", hop)
			}
			target := fixture.second
			if hop%2 == 0 {
				target = fixture.first
			}
			if action.Mode != "post" || action.GroupID != fixture.group || action.Output != output ||
				action.ChainKey != fmt.Sprintf("probe/repo#%d", 99+hop) || !strings.HasPrefix(action.Text, "@"+target+"\n") ||
				utf8.RuneCountInString(action.Text) > 4000 {
				t.Fatalf("hop=%d lost relay intent or exceeded tool text bounds", hop)
			}
			script = action.Text
		}
	}
}
