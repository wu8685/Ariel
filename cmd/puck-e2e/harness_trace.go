package main

import (
	"runtime"
	"strings"
)

// harnessCaller names the scenario helper that started a wait (p2WaitAuth,
// scenarioP2ExpiryTimer, ...) so harness-step lines say what was awaited.
func harnessCaller() string {
	for skip := 2; skip < 8; skip++ {
		pc, _, _, ok := runtime.Caller(skip)
		if !ok {
			break
		}
		name := runtime.FuncForPC(pc).Name()
		if index := strings.LastIndex(name, "."); index >= 0 {
			name = name[index+1:]
		}
		if name == "" || strings.HasPrefix(name, "func") || name == "awaitGroup" || name == "p2Await" {
			continue
		}
		return name
	}
	return "unknown"
}
