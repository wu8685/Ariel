package main

import (
	"sync"
	"time"

	"github.com/wu8685/Ariel/internal/puck"
)

type p2HarnessClock struct {
	mu        sync.Mutex
	now       time.Time
	realSince time.Time
	timers    map[int]*p2HarnessTimer
	nextID    int
}

type p2HarnessTimer struct {
	clock   *p2HarnessClock
	id      int
	at      time.Time
	call    func()
	stopped bool
	real    *time.Timer
}

func (timer *p2HarnessTimer) Stop() bool {
	timer.clock.mu.Lock()
	defer timer.clock.mu.Unlock()
	wasActive := !timer.stopped
	timer.stopped = true
	delete(timer.clock.timers, timer.id)
	if timer.real != nil {
		timer.real.Stop()
	}
	return wasActive
}

func newP2HarnessClock(now time.Time) *p2HarnessClock {
	return &p2HarnessClock{now: now, timers: map[int]*p2HarnessTimer{}}
}

func (clock *p2HarnessClock) runInRealTime() {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.realSince = time.Now()
}

func (clock *p2HarnessClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.nowLocked()
}

func (clock *p2HarnessClock) nowLocked() time.Time {
	if !clock.realSince.IsZero() {
		return clock.now.Add(time.Since(clock.realSince))
	}
	return clock.now
}

func (clock *p2HarnessClock) AfterFunc(delay time.Duration, call func()) puck.WakeTimer {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.nextID++
	timer := &p2HarnessTimer{clock: clock, id: clock.nextID, at: clock.nowLocked().Add(delay), call: call}
	clock.timers[clock.nextID] = timer
	if !clock.realSince.IsZero() {
		timer.real = time.AfterFunc(delay, func() { clock.fire(timer.id) })
	}
	return timer
}

func (clock *p2HarnessClock) fire(id int) {
	clock.mu.Lock()
	timer := clock.timers[id]
	if timer == nil || timer.stopped || timer.at.After(clock.nowLocked()) {
		clock.mu.Unlock()
		return
	}
	delete(clock.timers, id)
	timer.stopped = true
	clock.mu.Unlock()
	timer.call()
}

func (clock *p2HarnessClock) advance(duration time.Duration) {
	clock.mu.Lock()
	clock.now = clock.nowLocked().Add(duration)
	if !clock.realSince.IsZero() {
		clock.realSince = time.Now()
	}
	var calls []func()
	for id, timer := range clock.timers {
		if timer.real != nil {
			timer.real.Stop()
		}
		if !timer.at.After(clock.now) {
			delete(clock.timers, id)
			timer.stopped = true
			calls = append(calls, timer.call)
		} else if !clock.realSince.IsZero() {
			timer.real = time.AfterFunc(timer.at.Sub(clock.now), func() { clock.fire(id) })
		}
	}
	clock.mu.Unlock()
	for _, call := range calls {
		call()
	}
}
