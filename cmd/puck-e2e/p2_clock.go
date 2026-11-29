package main

import (
	"sync"
	"time"

	"github.com/wu8685/Ariel/internal/puck"
)

type p2HarnessClock struct {
	mu     sync.Mutex
	now    time.Time
	timers map[int]*p2HarnessTimer
	nextID int
}

type p2HarnessTimer struct {
	clock   *p2HarnessClock
	at      time.Time
	call    func()
	stopped bool
}

func (timer *p2HarnessTimer) Stop() bool {
	timer.clock.mu.Lock()
	defer timer.clock.mu.Unlock()
	wasActive := !timer.stopped
	timer.stopped = true
	return wasActive
}

func newP2HarnessClock(now time.Time) *p2HarnessClock {
	clock := &p2HarnessClock{now: now, timers: map[int]*p2HarnessTimer{}}
	return clock
}

func (clock *p2HarnessClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *p2HarnessClock) AfterFunc(delay time.Duration, call func()) puck.WakeTimer {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.nextID++
	timer := &p2HarnessTimer{clock: clock, at: clock.now.Add(delay), call: call}
	clock.timers[clock.nextID] = timer
	return timer
}

func (clock *p2HarnessClock) advance(duration time.Duration) {
	deadline := time.Now().Add(5 * time.Second)
	idle := 0
	for {
		clock.mu.Lock()
		target := clock.now.Add(duration)
		clock.now = clock.now.Add(duration)
		duration = 0
		var calls []func()
		for id, timer := range clock.timers {
			if timer.stopped || timer.at.After(target) {
				continue
			}
			clock.now = timer.at
			delete(clock.timers, id)
			calls = append(calls, timer.call)
		}
		clock.now = target
		clock.mu.Unlock()
		for _, call := range calls {
			call()
		}
		if len(calls) > 0 {
			idle = 0
			deadline = time.Now().Add(5 * time.Second)
		} else {
			idle++
		}
		if idle >= 10 || time.Now().After(deadline) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}
