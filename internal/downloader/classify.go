package downloader

import (
	"errors"
	"strings"

	"github.com/sajadabedi/reeleel/internal/library"
)

// ErrorClass categorizes failures for retry and backoff decisions.
type ErrorClass string

const (
	ErrorClassTransient   ErrorClass = "transient"
	ErrorClassRateLimited ErrorClass = "rate_limited"
	ErrorClassBotBlocked  ErrorClass = "bot_blocked"
	ErrorClassPermanent   ErrorClass = "permanent"
)

// ClassifyError inspects err and stderr output to decide whether retrying makes sense.
func ClassifyError(err error, stderr string) ErrorClass {
	if err == nil {
		return ""
	}
	if errors.Is(err, library.ErrUnsupportedItemType) ||
		errors.Is(err, library.ErrPathOutsideRoot) ||
		errors.Is(err, library.ErrMediaDirMissing) ||
		errors.Is(err, library.ErrSymlinkEscape) ||
		errors.Is(err, ErrReadOnlyDestination) ||
		errors.Is(err, ErrLocalTrailerExists) {
		return ErrorClassPermanent
	}

	combined := strings.ToLower(err.Error() + "\n" + stderr)
	// Normalize curly apostrophe from YouTube bot-check messages.
	combined = strings.ReplaceAll(combined, "\u2019", "'")

	botBlockIndicators := []string{
		"confirm you're not a bot",
		"use --cookies-from-browser or --cookies for the authentication",
	}
	for _, needle := range botBlockIndicators {
		if strings.Contains(combined, needle) {
			return ErrorClassBotBlocked
		}
	}

	rateLimitIndicators := []string{
		"http error 429",
		"429: too many requests",
		"too many requests",
		"rate-limit",
		"rate limit",
	}
	for _, needle := range rateLimitIndicators {
		if strings.Contains(combined, needle) {
			return ErrorClassRateLimited
		}
	}

	permanentIndicators := []string{
		"video unavailable",
		"private video",
		"this video has been removed",
		"this video is no longer available",
		"members-only",
		"copyright",
		"account associated with this video has been terminated",
		"read-only file system",
		"permission denied",
		"invalid candidate url",
		"outside media root",
		"symlink escapes",
		"media directory not found",
		"no suitable trailer candidate",
		"unsupported url",
	}
	for _, needle := range permanentIndicators {
		if strings.Contains(combined, needle) {
			return ErrorClassPermanent
		}
	}

	return ErrorClassTransient
}
