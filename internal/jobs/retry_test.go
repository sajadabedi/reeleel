package jobs

import (
	"testing"
	"time"

	"github.com/sajadabedi/reeleel/internal/downloader"
)

func TestRetryPolicyDecisions(t *testing.T) {
	policy := DefaultRetryPolicy()

	d := policy.Decide(downloader.ErrorClassPermanent, 1)
	if d.Retry {
		t.Fatalf("permanent failure should never retry, got %+v", d)
	}

	d1 := policy.Decide(downloader.ErrorClassTransient, 1)
	if !d1.Retry || d1.Delay != 1*time.Minute {
		t.Fatalf("expected 1m transient retry on attempt 1, got %+v", d1)
	}
	d2 := policy.Decide(downloader.ErrorClassTransient, 2)
	if !d2.Retry || d2.Delay != 2*time.Minute {
		t.Fatalf("expected 2m transient retry on attempt 2, got %+v", d2)
	}
	d3 := policy.Decide(downloader.ErrorClassTransient, 3)
	if d3.Retry {
		t.Fatalf("expected no retry after 3rd transient attempt, got %+v", d3)
	}

	r1 := policy.Decide(downloader.ErrorClassRateLimited, 1)
	r3 := policy.Decide(downloader.ErrorClassRateLimited, 3)
	r4 := policy.Decide(downloader.ErrorClassRateLimited, 4)
	if !r1.Retry || r1.Delay != 5*time.Minute {
		t.Fatalf("expected 5m rate-limit delay, got %+v", r1)
	}
	if !r3.Retry || r3.Delay != 20*time.Minute {
		t.Fatalf("expected 20m rate-limit delay on attempt 3, got %+v", r3)
	}
	if r4.Retry {
		t.Fatalf("expected no retry after 4th rate-limit attempt, got %+v", r4)
	}

	for _, tc := range []struct {
		streak int
		want   time.Duration
	}{
		{1, 15 * time.Minute},
		{2, 30 * time.Minute},
		{3, 60 * time.Minute},
		{4, 2 * time.Hour},
		{6, 4 * time.Hour},
	} {
		if got := BotBlockCooldown(tc.streak); got != tc.want {
			t.Fatalf("BotBlockCooldown(%d) = %v, want %v", tc.streak, got, tc.want)
		}
	}
}
