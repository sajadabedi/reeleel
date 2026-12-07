package config

import (
	"regexp"
	"sort"
	"strings"
)

const redactedMarker = "[REDACTED]"

var (
	tokenHeaderPattern = regexp.MustCompile(`(?i)(Token=")([^"]+)(")`)
	bearerPattern      = regexp.MustCompile(`(?i)(Bearer\s+)([A-Za-z0-9._~+/=-]+)`)
	queryKeyPattern    = regexp.MustCompile(`(?i)([?&](?:api_key|token|access_token)=)([^&\s]+)`)
)

// Redactor scrubs configured secret strings and common auth patterns from text.
type Redactor struct {
	secrets []string
}

// NewRedactor creates a Redactor that scrubs every non-empty secret string provided.
func NewRedactor(secrets ...string) *Redactor {
	seen := make(map[string]struct{}, len(secrets))
	cleaned := make([]string, 0, len(secrets))
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		cleaned = append(cleaned, s)
	}
	// Replace longest secrets first so overlapping substrings don't leave fragments.
	sort.Slice(cleaned, func(i, j int) bool {
		return len(cleaned[i]) > len(cleaned[j])
	})
	return &Redactor{secrets: cleaned}
}

// String replaces any known secret or credential header/query pattern in s.
func (r *Redactor) String(s string) string {
	if s == "" {
		return s
	}
	out := s
	if r != nil {
		for _, sec := range r.secrets {
			out = strings.ReplaceAll(out, sec, redactedMarker)
		}
	}
	out = tokenHeaderPattern.ReplaceAllString(out, "${1}"+redactedMarker+"${3}")
	out = bearerPattern.ReplaceAllString(out, "${1}"+redactedMarker)
	out = queryKeyPattern.ReplaceAllString(out, "${1}"+redactedMarker)
	return out
}

// Error returns a redacted error message string, or "" when err is nil.
func (r *Redactor) Error(err error) string {
	if err == nil {
		return ""
	}
	return r.String(err.Error())
}
