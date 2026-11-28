package main

import (
	"testing"
)

func TestP2WakeRestartCountsOnlyTargetBrain(t *testing.T) {
	stack := &stack{}
	stack.recordBrainTurn("target", "target-turn")
	stack.recordBrainTurn("other", "other-turn")
	selected := stack.drainBrainTurnsFor("target")
	if len(selected) != 1 || selected[0] != "target-turn" {
		t.Fatal("wake restart counted another assistant's accepted turn")
	}
	remaining := stack.drainBrainTurns()
	if len(remaining) != 1 || remaining[0] != "other-turn" {
		t.Fatal("scoped observation discarded unrelated accepted turns")
	}
	if len(stack.drainBrainTurnsFor("target")) != 0 {
		t.Fatal("an accepted turn was counted twice")
	}
}
