package puck

import (
	"context"
	"time"
)

type WakeTimer interface {
	Stop() bool
}

type WakeClock interface {
	Now() time.Time
	AfterFunc(time.Duration, func()) WakeTimer
}

type realWakeClock struct{}

func (realWakeClock) Now() time.Time { return time.Now() }
func (realWakeClock) AfterFunc(delay time.Duration, call func()) WakeTimer {
	return time.AfterFunc(delay, call)
}

type wakeAlarm struct {
	assistantID string
	generation  uint64
}

func (m *Module) armWakeTimerLocked(ctx context.Context) {
	m.wakeGeneration++
	if m.wakeTimer != nil {
		m.wakeTimer.Stop()
		m.wakeTimer = nil
	}
	if ctx.Err() != nil || m.rootCtx.Err() != nil {
		return
	}
	ids, err := m.store.AssistantsWithWakes(ctx)
	if err != nil {
		return
	}
	var next time.Time
	target := ""
	for _, id := range ids {
		if m.pendingTurn(id).turnID != "" {
			continue
		}
		assistant, err := m.store.Assistant(ctx, id)
		if err != nil || !m.brainReady(assistant.BrainDeviceID) {
			continue
		}
		wakes, err := m.store.BrainWakes(ctx, id)
		if err != nil {
			continue
		}
		for _, wake := range wakes {
			if suspended, err := m.store.groupTaskWakeSuspended(ctx, wake); err != nil || suspended {
				continue
			}
			if target == "" || wake.NotBefore.Before(next) {
				target, next = id, wake.NotBefore
			}
		}
	}
	if target == "" {
		return
	}
	alarm := wakeAlarm{assistantID: target, generation: m.wakeGeneration}
	m.wakeTimer = m.wakeClock.AfterFunc(max(time.Duration(0), next.Sub(m.now())), func() {
		select {
		case m.wakeAlarm <- alarm:
		case <-m.rootCtx.Done():
		}
	})
}
