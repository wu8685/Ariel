package puck

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type fixtureWakeClock struct {
	mu     sync.Mutex
	at     time.Time
	timers []*fixtureWakeTimer
}

type fixtureWakeTimer struct {
	clock    *fixtureWakeClock
	at       time.Time
	callback func()
	stopped  bool
}

func (clock *fixtureWakeClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.at
}

func (clock *fixtureWakeClock) AfterFunc(delay time.Duration, callback func()) WakeTimer {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	timer := &fixtureWakeTimer{clock: clock, at: clock.at.Add(delay), callback: callback}
	clock.timers = append(clock.timers, timer)
	return timer
}

func (timer *fixtureWakeTimer) Stop() bool {
	timer.clock.mu.Lock()
	defer timer.clock.mu.Unlock()
	wasActive := !timer.stopped
	timer.stopped = true
	return wasActive
}

func (clock *fixtureWakeClock) advance(to time.Time) {
	clock.mu.Lock()
	clock.at = to
	var calls []func()
	for _, timer := range clock.timers {
		if !timer.stopped && !timer.at.After(to) {
			timer.stopped = true
			calls = append(calls, timer.callback)
		}
	}
	clock.mu.Unlock()
	for _, call := range calls {
		call()
	}
}

func Test0152FutureWakeRearmsAfterRestartWithFakeClock(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)}
	bridge := &fakeModuleBridge{}
	module, err := NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	id := seedWatchAssistant(t, module)
	other := Assistant{ID: "other", Name: "Other", BrainDeviceID: "brain-a", BrainCWD: "agent-managed", BrainThreadID: "other-brain", Status: "ready", ToolsetVersion: 14}
	if err := module.store.CreateAssistant(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := module.store.CreateGroup(ctx, Group{ID: "timer-group", Name: "Timer", Members: []GroupMember{{AssistantID: id, Name: "Helper"}, {AssistantID: other.ID, Name: other.Name}}}); err != nil {
		t.Fatal(err)
	}
	for index := 0; index < 20; index++ {
		if err := module.store.RecordWake(ctx, id, fmt.Sprintf("group:previous-%d", index), clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sendGroupFixture(t, module, "timer-group", "future-mention", "@Helper")
	before, err := module.store.BrainWakeByTask(ctx, id, "group:future-mention")
	if err != nil || !before.NotBefore.Equal(clock.Now().Add(time.Minute)) {
		t.Fatal("wake not deferred")
	}
	if err := module.Close(); err != nil {
		t.Fatal(err)
	}
	module, err = NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	after, err := module.store.BrainWakeByTask(ctx, id, before.TaskKey)
	if err != nil || before != after {
		t.Fatal("restart altered queued wake")
	}
	waitFor(t, func() bool {
		clock.mu.Lock()
		defer clock.mu.Unlock()
		for _, timer := range clock.timers {
			if !timer.stopped && timer.at.Equal(before.NotBefore) {
				return true
			}
		}
		return false
	})
	clock.advance(before.NotBefore)
	waitFor(t, func() bool { return len(groupStarts(bridge)) == 1 })
	clock.advance(before.NotBefore.Add(time.Minute))
	if len(groupStarts(bridge)) != 1 {
		t.Fatal("timer duplicated delivery")
	}
}
