package downloader

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sajadabedi/reeleel/internal/library"
)

func TestClassifyError(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		stderr string
		want   ErrorClass
	}{
		{"nil error", nil, "", ""},
		{"429 rate limit", errors.New("exit 1"), "ERROR: HTTP Error 429: Too Many Requests", ErrorClassRateLimited},
		{"youtube session rate limit", errors.New("exit 1"), "ERROR: [youtube] abc12345678: This content isn't available, try again later. The current session has been rate-limited by YouTube for up to an hour.", ErrorClassRateLimited},
		{"youtube bot check curly quote with cookies advice", errors.New("exit 1"), "ERROR: [youtube] abc12345678: Sign in to confirm you’re not a bot. Use --cookies-from-browser or --cookies for the authentication.", ErrorClassBotBlocked},
		{"youtube captcha challenge", errors.New("exit 1"), "ERROR: [youtube] abc12345678: YouTube is requiring a captcha challenge before playback", ErrorClassBotBlocked},
		{"private video with cookies advice", errors.New("exit 1"), "ERROR: [youtube] hQHpD5MHuM0: Private video. If the owner of this video has granted you access, please sign in. Use --cookies-from-browser or --cookies for the authentication.", ErrorClassPermanent},
		{"video unavailable private", errors.New("exit 1"), "ERROR: [youtube] abc12345678: Video unavailable. This video is private", ErrorClassPermanent},
		{"age-restricted error with cookies advice", errors.New("exit 1"), "ERROR: [youtube] abc12345678: Sign in to confirm your age. This video may be inappropriate for some users. Use --cookies-from-browser or --cookies for the authentication.", ErrorClassPermanent},
		{"age-restricted warning with cookies advice and 503", errors.New("exit 1"), "WARNING: [youtube] abc12345678: This video is age-restricted; some formats may be missing without authentication. Use --cookies-from-browser or --cookies for the authentication.\nERROR: HTTP Error 503: Service Unavailable", ErrorClassTransient},
		{"members-only with cookies advice", errors.New("exit 1"), "ERROR: [youtube] abc12345678: Join this channel to get access to members-only content like this video, and other exclusive perks. Use --cookies-from-browser or --cookies for the authentication.", ErrorClassPermanent},
		{"channel members with cookies advice", errors.New("exit 1"), "ERROR: [youtube] abc12345678: This video is available to this channel's members on level: Tier 1. Use --cookies-from-browser or --cookies for the authentication.", ErrorClassPermanent},
		{"geo-restricted video", errors.New("exit 1"), "ERROR: [youtube] abc12345678: The uploader has not made this video available in your country", ErrorClassPermanent},
		{"non-youtube login required with cookies advice", errors.New("exit 1"), "ERROR: [vimeo] 1084537: This video is only available for registered users. Use --cookies-from-browser or --cookies for the authentication.", ErrorClassPermanent},
		{"generic cookies advice alone", errors.New("exit 1"), "Use --cookies-from-browser or --cookies for the authentication.", ErrorClassTransient},
		{"video unavailable", errors.New("exit 1"), "ERROR: Video unavailable", ErrorClassPermanent},
		{"private video", errors.New("exit 1"), "ERROR: Private video", ErrorClassPermanent},
		{"symlink escape", fmt.Errorf("bad path: %w", library.ErrSymlinkEscape), "", ErrorClassPermanent},
		{"read-only dest", ErrReadOnlyDestination, "", ErrorClassPermanent},
		{"local exists", ErrLocalTrailerExists, "", ErrorClassPermanent},
		{"network timeout", errors.New("context deadline exceeded"), "", ErrorClassTransient},
		{"503 server error", errors.New("exit 1"), "HTTP Error 503: Service Unavailable", ErrorClassTransient},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyError(tc.err, tc.stderr); got != tc.want {
				t.Fatalf("ClassifyError() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsLocalDestinationError(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want bool
	}{
		{"read-only sentinel", ErrReadOnlyDestination.Error(), true},
		{"media dir missing sentinel", library.ErrMediaDirMissing.Error(), true},
		{"path outside root sentinel", library.ErrPathOutsideRoot.Error(), true},
		{"symlink escape sentinel", library.ErrSymlinkEscape.Error(), true},
		{"unsupported item type sentinel", library.ErrUnsupportedItemType.Error(), true},
		{"local trailer exists sentinel", ErrLocalTrailerExists.Error(), true},
		{"read-only file system", "yt-dlp download failed: read-only file system", true},
		{"permission denied", "yt-dlp download failed: permission denied", true},
		{"private video", "ERROR: [youtube] abc12345678: Private video. Sign in if you've been granted access to this video.", false},
		{"video unavailable", "ERROR: Video unavailable", false},
		{"no suitable candidate", "no suitable trailer candidate found", false},
		{"age restricted", "ERROR: [youtube] abc12345678: Sign in to confirm your age.", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsLocalDestinationError(tc.msg); got != tc.want {
				t.Fatalf("IsLocalDestinationError(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}
