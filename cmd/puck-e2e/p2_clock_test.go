package main

import (
	"testing"
	"time"
)

func TestP2HarnessClockFiresOnlyDueTimers(t *testing.T) {
	clock := newP2HarnessClock(time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC))
	calls := 0
	clock.AfterFunc(30*time.Minute, func() { calls++ })
	clock.advance(29 * time.Minute)
	if calls != 0 {
		t.Fatal("timer fired before its persisted deadline")
	}
	clock.advance(2 * time.Minute)
	if calls != 1 {
		t.Fatalf("timer calls=%d", calls)
	}
	clock.advance(time.Hour)
	if calls != 1 {
		t.Fatal("timer fired more than once")
	}
}
