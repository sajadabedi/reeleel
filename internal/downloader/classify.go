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
	// Normalize curly apostrophes from YouTube error messages.
	combined = strings.ReplaceAll(combined, "\u2019", "'")
	combined = strings.ReplaceAll(combined, "\u2018", "'")

	botBlockIndicators := []string{
		"confirm you're not a bot",
		"prove you're not a bot",
		"verify you're not a bot",
		"youtube is requiring a captcha challenge",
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
		"this video is private",
		"granted you access",
		"sign in to confirm your age",
		"this video may be inappropriate for some users",
		"this video has been removed",
		"this video is no longer available",
		"members-only",
		"join this channel to get access",
		"available to this channel's members",
		"requires payment to watch",
		"uploader has not made this video available in your country",
		"not available from your location",
		"only available for registered users",
		"login details are needed to download this content",
		"copyright",
		"account associated with this video has been terminated",
		"invalid candidate url",
		"no suitable trailer candidate",
		"unsupported url",
	}
	if IsLocalDestinationError(combined) {
		return ErrorClassPermanent
	}
	for _, needle := range permanentIndicators {
		if strings.Contains(combined, needle) {
			return ErrorClassPermanent
		}
	}

	return ErrorClassTransient
}

var localDestinationIndicators = []string{
	"read-only file system",
	"read-only or not writable",
	"permission denied",
	"operation not permitted",
	"outside media root",
	"symlink escapes",
	"media directory not found",
	"unsupported item type",
	"local trailer already exists",
}

// IsLocalDestinationError reports whether errMsg describes a local filesystem, path, or
// destination error rather than an unavailable remote trailer source.
func IsLocalDestinationError(errMsg string) bool {
	lower := strings.ToLower(errMsg)
	for _, needle := range localDestinationIndicators {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
