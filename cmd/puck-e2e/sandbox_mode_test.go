package main

import (
	"context"
	"strings"
	"testing"
)

func TestRealGitHubSandboxCannotReuseGateIsolation(t *testing.T) {
	for _, fake := range []bool{false, true} {
		_, err := execute(context.Background(), options{Fake: fake, RealGitHubSandbox: true, Root: t.TempDir(), Socket: "fixture"})
		if err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("fake=%t err=%v", fake, err)
		}
	}
}
