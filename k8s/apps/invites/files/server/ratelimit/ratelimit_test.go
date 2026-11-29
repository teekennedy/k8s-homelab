package ratelimit_test

import (
	"testing"
	"time"

	"git.msng.to/teekennedy/k8s-homelab/invites/ratelimit"
)

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := ratelimit.New(time.Minute, 2, 2, func() time.Time { return now })
	for i, want := range []bool{true, true, false} {
		if got := l.Allow("a"); got != want {
			t.Errorf("attempt %d: got %v", i, got)
		}
	}
	if !l.Allow("b") {
		t.Error("keys must not share a limit")
	}
	if l.Allow("c") {
		t.Error("a full limiter must refuse new keys, not forget busy ones")
	}
	now = now.Add(2 * time.Minute)
	if !l.Allow("c") {
		t.Error("refilled keys must make room for new ones")
	}
}
