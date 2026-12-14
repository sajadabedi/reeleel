package candidates

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	youtubeIDRegex = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

	// ErrInvalidCandidateURL indicates a malformed or unsafe candidate URL/ID.
	ErrInvalidCandidateURL = errors.New("invalid candidate URL or video ID")
)

// ExtractYouTubeID extracts and validates an 11-character YouTube video ID from a URL or bare ID.
func ExtractYouTubeID(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if youtubeIDRegex.MatchString(trimmed) {
		return trimmed, true
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "youtu.be", "www.youtu.be":
		seg := strings.Trim(strings.Split(strings.TrimPrefix(u.Path, "/"), "/")[0], "/")
		if youtubeIDRegex.MatchString(seg) {
			return seg, true
		}
		return "", false
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com", "youtube-nocookie.com", "www.youtube-nocookie.com":
		if v := strings.TrimSpace(u.Query().Get("v")); youtubeIDRegex.MatchString(v) {
			return v, true
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 2 {
			switch parts[0] {
			case "embed", "shorts", "v", "live":
				if youtubeIDRegex.MatchString(parts[1]) {
					return parts[1], true
				}
			}
		}
		return "", false
	default:
		return "", false
	}
}

// NormalizeCandidateInput validates a candidate URL or bare 11-char YouTube video ID
// and returns a normalized HTTP(S) URL along with the extracted YouTube ID if applicable.
func NormalizeCandidateInput(input string) (normalizedURL string, videoID string, err error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: empty input", ErrInvalidCandidateURL)
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", "", fmt.Errorf("%w: whitespace not allowed", ErrInvalidCandidateURL)
	}
	if youtubeIDRegex.MatchString(trimmed) && !strings.HasPrefix(trimmed, "--") {
		return "https://www.youtube.com/watch?v=" + trimmed, trimmed, nil
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", "", fmt.Errorf("%w: input cannot start with '-'", ErrInvalidCandidateURL)
	}

	u, parseErr := url.Parse(trimmed)
	if parseErr != nil {
		return "", "", fmt.Errorf("%w: %v", ErrInvalidCandidateURL, parseErr)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", fmt.Errorf("%w: scheme must be http or https", ErrInvalidCandidateURL)
	}
	if u.Host == "" {
		return "", "", fmt.Errorf("%w: missing host", ErrInvalidCandidateURL)
	}

	if id, ok := ExtractYouTubeID(trimmed); ok {
		return "https://www.youtube.com/watch?v=" + id, id, nil
	}
	return u.String(), "", nil
}

// IsYouTubeURL reports whether rawURL points to YouTube.
func IsYouTubeURL(rawURL string) bool {
	if _, ok := ExtractYouTubeID(rawURL); ok {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "youtu.be" || host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") || host == "youtube-nocookie.com" || host == "www.youtube-nocookie.com"
}
