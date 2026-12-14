package jobs

import (
	"time"

	"github.com/sajadabedi/reeleel/internal/downloader"
)

// RetryPolicy configures retry limits and exponential backoff delays.
type RetryPolicy struct {
	TransientBaseDelay   time.Duration
	TransientMaxAttempts int
	RateLimitBaseDelay   time.Duration
	RateLimitMaxAttempts int
	BotBlockCooldownFn   func(streak int) time.Duration
}

// RetryDecision expresses whether and when a failed job should be retried.
type RetryDecision struct {
	Retry       bool
	Delay       time.Duration
	MaxAttempts int
}

// DefaultRetryPolicy returns production retry defaults suitable for Jellyfin & YouTube.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		TransientBaseDelay:   1 * time.Minute,
		TransientMaxAttempts: 3,
		RateLimitBaseDelay:   5 * time.Minute,
		RateLimitMaxAttempts: 4,
	}
}

// Decide determines retry eligibility and delay based on error class and current attempt count.
func (p RetryPolicy) Decide(class downloader.ErrorClass, attemptCount int) RetryDecision {
	switch class {
	case downloader.ErrorClassPermanent:
		return RetryDecision{Retry: false, MaxAttempts: attemptCount}
	case downloader.ErrorClassRateLimited:
		maxAtt := p.RateLimitMaxAttempts
		if maxAtt <= 0 {
			maxAtt = 4
		}
		if attemptCount >= maxAtt {
			return RetryDecision{Retry: false, MaxAttempts: maxAtt}
		}
		base := p.RateLimitBaseDelay
		if base <= 0 {
			base = 5 * time.Minute
		}
		shift := attemptCount - 1
		if shift < 0 {
			shift = 0
		}
		delay := base * time.Duration(1<<shift)
		return RetryDecision{Retry: true, Delay: delay, MaxAttempts: maxAtt}
	default:
		maxAtt := p.TransientMaxAttempts
		if maxAtt <= 0 {
			maxAtt = 3
		}
		if attemptCount >= maxAtt {
			return RetryDecision{Retry: false, MaxAttempts: maxAtt}
		}
		base := p.TransientBaseDelay
		if base <= 0 {
			base = 1 * time.Minute
		}
		shift := attemptCount - 1
		if shift < 0 {
			shift = 0
		}
		delay := base * time.Duration(1<<shift)
		return RetryDecision{Retry: true, Delay: delay, MaxAttempts: maxAtt}
	}
}

// BotBlockCooldown returns the manager-wide pause for a bot-block streak using policy overrides when set.
func (p RetryPolicy) BotBlockCooldown(streak int) time.Duration {
	if p.BotBlockCooldownFn != nil {
		return p.BotBlockCooldownFn(streak)
	}
	return BotBlockCooldown(streak)
}

// RateLimitCooldown calculates the manager-wide YouTube pause after consecutive rate limits.
func RateLimitCooldown(streak int) time.Duration {
	switch {
	case streak <= 1:
		return 5 * time.Minute
	case streak == 2:
		return 15 * time.Minute
	case streak == 3:
		return 30 * time.Minute
	default:
		return 60 * time.Minute
	}
}

// BotBlockCooldown calculates the manager-wide YouTube pause after consecutive bot-check challenges.
func BotBlockCooldown(streak int) time.Duration {
	switch {
	case streak <= 1:
		return 15 * time.Minute
	case streak == 2:
		return 30 * time.Minute
	case streak == 3:
		return 60 * time.Minute
	case streak == 4:
		return 2 * time.Hour
	default:
		return 4 * time.Hour
	}
}
