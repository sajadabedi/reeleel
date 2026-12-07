package config

import (
	"errors"
	"strings"
	"testing"
)

func TestRedactor(t *testing.T) {
	r := NewRedactor("jf-secret-123", "svc-token-xyz", "tmdb-abc-999", "")

	input := `GET https://api.themoviedb.org/3/movie/42/videos?api_key=tmdb-abc-999&language=en failed with Authorization: MediaBrowser Token="jf-secret-123" and Bearer svc-token-xyz and extra query ?token=ephemeral99`
	got := r.String(input)

	for _, leaked := range []string{"jf-secret-123", "svc-token-xyz", "tmdb-abc-999", "ephemeral99"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redacted output leaked secret %q: %s", leaked, got)
		}
	}
	if !strings.Contains(got, `Token="[REDACTED]"`) {
		t.Fatalf("expected Token header to remain recognizable with redacted value, got: %s", got)
	}
	if !strings.Contains(got, `Bearer [REDACTED]`) {
		t.Fatalf("expected Bearer token to be redacted, got: %s", got)
	}

	if gotErr := r.Error(errors.New("err with jf-secret-123")); strings.Contains(gotErr, "jf-secret-123") {
		t.Fatalf("expected error string redacted, got: %s", gotErr)
	}
	if r.Error(nil) != "" {
		t.Fatalf("expected empty string for nil error")
	}
}
