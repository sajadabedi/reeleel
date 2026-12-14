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
		{"youtube bot check curly quote", errors.New("exit 1"), "ERROR: Sign in to confirm you’re not a bot", ErrorClassBotBlocked},
		{"youtube cookies authentication prompt", errors.New("exit 1"), "Use --cookies-from-browser or --cookies for the authentication.", ErrorClassBotBlocked},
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
