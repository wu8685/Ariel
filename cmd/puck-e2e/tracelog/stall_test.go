package tracelog

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type clockReading struct {
	wall time.Time
	mono time.Duration
}

// scriptedClock hands the detector one reading per call, so every tick reads
// exactly the value the test supplied, with no timing races.
type scriptedClock struct {
	readings chan clockReading
	wall     time.Time
	mono     time.Duration
}

func (c *scriptedClock) read() (time.Time, time.Duration) {
	reading := <-c.readings
	return reading.wall, reading.mono
}

func (c *scriptedClock) supply(wall, mono time.Duration) {
	c.wall, c.mono = c.wall.Add(wall), c.mono+mono
	c.readings <- clockReading{c.wall, c.mono}
}

func TestStallDetectorLogsWallAndMonotonicGaps(t *testing.T) {
	var buf bytes.Buffer
	restore := SetOutput(&buf)
	defer restore()
	clock := &scriptedClock{readings: make(chan clockReading), wall: time.Date(2026, 11, 29, 22, 1, 1, 0, time.UTC)}
	ticks := make(chan time.Time)
	stop := runStallDetector(context.Background(), ticks, clock.read, time.Second, 5*time.Second)
	clock.supply(0, 0) // the detector's starting reading
	tick := func(wall, mono time.Duration) {
		ticks <- time.Time{}
		clock.supply(wall, mono)
	}
	tick(time.Second, time.Second)                     // normal
	tick(244*time.Second, 244*time.Second)             // frozen process: both clocks advance
	tick(time.Second, time.Second)                     // normal
	tick(88*time.Second, 9*time.Second)                // host suspend: monotonic stops
	tick(4900*time.Millisecond, 4900*time.Millisecond) // under threshold
	tick(0, 0)                                         // no gap; once supplied, every earlier tick has been handled
	stop()

	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		events = append(events, event)
	}
	if len(events) != 2 {
		t.Fatalf("events=%v, want 2 stalls", events)
	}
	frozen, suspended := events[0], events[1]
	if frozen["event"] != "process-stall" || frozen["wallGapMs"] != float64(244000) || frozen["monotonicGapMs"] != float64(244000) || frozen["suspendedMs"] != float64(0) {
		t.Fatalf("frozen stall=%v", frozen)
	}
	if frozen["since"] != "2026-11-29T22:01:02Z" {
		t.Fatalf("frozen since=%v", frozen["since"])
	}
	if suspended["wallGapMs"] != float64(88000) || suspended["monotonicGapMs"] != float64(9000) || suspended["suspendedMs"] != float64(79000) || suspended["gapMs"] != float64(88000) {
		t.Fatalf("suspended stall=%v", suspended)
	}
}

func TestStallDetectorStopsOnContextAndStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stop := StartStallDetector(ctx, time.Millisecond, time.Hour)
	cancel()
	finished := make(chan struct{})
	go func() { stop(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("stall detector did not stop")
	}
	stop2 := StartStallDetector(context.Background(), time.Millisecond, time.Hour)
	stop2()
}
