package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestP2CardChecksNameTheFailingStep(t *testing.T) {
	checks, ok := p2CardChecks("timer-card", errors.New("group send failed"), 3*time.Millisecond, false, 0, "", false, 0, "")
	if ok || len(checks) != 3 || checks[0].Name != "timer-card-send" || checks[0].Pass || !strings.Contains(checks[0].Detail, "group send failed") || checks[1].Detail != "not-run" {
		t.Fatalf("send failure checks=%+v", checks)
	}
	checks, ok = p2CardChecks("timer-card", nil, time.Millisecond, false, 20*time.Second, "latestStatus= latestSet=false pendingCount=0", false, 0, "")
	if ok || !checks[0].Pass || checks[1].Pass || !strings.Contains(checks[1].Detail, "ms=20000") || !strings.Contains(checks[1].Detail, "pendingCount=0") || checks[2].Detail != "not-run" {
		t.Fatalf("pending failure checks=%+v", checks)
	}
	checks, ok = p2CardChecks("timer-card", nil, time.Millisecond, true, time.Second, "pendingCount=1", false, 20*time.Second, "busyTurnSet=true")
	if ok || !checks[1].Pass || checks[2].Pass || !strings.Contains(checks[2].Detail, "busyTurnSet=true") {
		t.Fatalf("idle failure checks=%+v", checks)
	}
	if _, ok := p2CardChecks("timer-card", nil, 0, true, 0, "", true, 0, ""); !ok {
		t.Fatal("all steps passed but checks failed")
	}
}
