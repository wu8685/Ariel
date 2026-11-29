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

func TestP2HarnessClockPreservesNormalTimers(t *testing.T) {
	clock := newP2HarnessClock(time.Now())
	clock.runInRealTime()
	fired := make(chan struct{}, 1)
	clock.AfterFunc(time.Millisecond, func() { fired <- struct{}{} })
	select {
	case <-fired:
	case <-time.After(time.Second):
		t.Fatal("ordinary harness timers stopped advancing")
	}
	later := make(chan struct{}, 1)
	timer := clock.AfterFunc(time.Hour, func() { later <- struct{}{} })
	if !timer.Stop() || timer.Stop() {
		t.Fatal("timer Stop result did not reflect its state")
	}
	clock.advance(2 * time.Hour)
	select {
	case <-later:
		t.Fatal("stopped timer fired after clock advance")
	default:
	}
	clock.mu.Lock()
	defer clock.mu.Unlock()
	if len(clock.timers) != 0 {
		t.Fatal("completed timers were retained")
	}
}
