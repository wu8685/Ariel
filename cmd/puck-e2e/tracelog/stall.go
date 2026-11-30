package tracelog

import (
	"context"
	"time"
)

// StallClock returns the wall clock with its monotonic reading stripped and
// the monotonic time elapsed since the detector started. A suspended host
// stops the monotonic clock (#109: VM fork pauses, laptop sleep) while a
// frozen or starved process lets both advance; logging both tells them apart.
type StallClock func() (wall time.Time, monotonic time.Duration)

func systemStallClock() StallClock {
	start := time.Now()
	return func() (time.Time, time.Duration) {
		now := time.Now()
		return now.Round(0), now.Sub(start)
	}
}

// StartStallDetector logs a harness "process-stall" event whenever two
// consecutive ticks are more than threshold apart on either clock. The
// returned stop function ends the goroutine and waits for it.
func StartStallDetector(ctx context.Context, interval, threshold time.Duration) func() {
	ticker := time.NewTicker(interval)
	stop := runStallDetector(ctx, ticker.C, systemStallClock(), interval, threshold)
	return func() {
		stop()
		ticker.Stop()
	}
}

func runStallDetector(ctx context.Context, ticks <-chan time.Time, clock StallClock, interval, threshold time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		lastWall, lastMono := clock()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks:
			}
			wall, mono := clock()
			wallGap, monoGap := wall.Sub(lastWall), mono-lastMono
			if wallGap > threshold || monoGap > threshold {
				Event("process-stall", "harness", "process-stall", map[string]any{
					"gapMs": max(wallGap, monoGap).Milliseconds(), "wallGapMs": wallGap.Milliseconds(), "monotonicGapMs": monoGap.Milliseconds(),
					"suspendedMs": (wallGap - monoGap).Milliseconds(), "intervalMs": interval.Milliseconds(), "thresholdMs": threshold.Milliseconds(),
					"since": lastWall.Format(time.RFC3339Nano),
				})
			}
			lastWall, lastMono = wall, mono
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
