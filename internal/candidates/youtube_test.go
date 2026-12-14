package candidates

import (
	"errors"
	"testing"
)

func TestExtractYouTubeID(t *testing.T) {
	cases := []struct {
		input  string
		wantID string
		wantOK bool
	}{
		{"dQw4w9WgXcQ", "dQw4w9WgXcQ", true},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", "dQw4w9WgXcQ", true},
		{"https://youtube.com/watch?feature=share&v=aqz-KE-bpKQ&t=10", "aqz-KE-bpKQ", true},
		{"https://m.youtube.com/watch?v=8hP9D6kZseM", "8hP9D6kZseM", true},
		{"https://music.youtube.com/watch?v=8hP9D6kZseM", "8hP9D6kZseM", true},
		{"https://youtu.be/8hP9D6kZseM?si=abc", "8hP9D6kZseM", true},
		{"https://www.youtube.com/embed/8hP9D6kZseM", "8hP9D6kZseM", true},
		{"https://www.youtube.com/shorts/8hP9D6kZseM", "8hP9D6kZseM", true},
		{"https://www.youtube.com/v/8hP9D6kZseM", "8hP9D6kZseM", true},
		{"https://www.youtube-nocookie.com/embed/8hP9D6kZseM", "8hP9D6kZseM", true},
		{"https://vimeo.com/1084537", "", false},
		{"https://www.youtube.com/watch?v=short", "", false},
		{"", "", false},
	}

	for _, tc := range cases {
		gotID, gotOK := ExtractYouTubeID(tc.input)
		if gotOK != tc.wantOK || gotID != tc.wantID {
			t.Fatalf("ExtractYouTubeID(%q) = (%q, %v), want (%q, %v)", tc.input, gotID, gotOK, tc.wantID, tc.wantOK)
		}
	}
}

func TestNormalizeCandidateInput(t *testing.T) {
	urlOut, idOut, err := NormalizeCandidateInput("8hP9D6kZseM")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if urlOut != "https://www.youtube.com/watch?v=8hP9D6kZseM" || idOut != "8hP9D6kZseM" {
		t.Fatalf("got (%q, %q)", urlOut, idOut)
	}

	urlOut, idOut, err = NormalizeCandidateInput("https://youtu.be/8hP9D6kZseM")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if urlOut != "https://www.youtube.com/watch?v=8hP9D6kZseM" || idOut != "8hP9D6kZseM" {
		t.Fatalf("got (%q, %q)", urlOut, idOut)
	}

	urlOut, idOut, err = NormalizeCandidateInput("https://download.blender.org/durian/trailer/sintel_trailer-720p.mp4")
	if err != nil {
		t.Fatalf("unexpected error for direct mp4 URL: %v", err)
	}
	if idOut != "" || urlOut != "https://download.blender.org/durian/trailer/sintel_trailer-720p.mp4" {
		t.Fatalf("unexpected direct URL result: (%q, %q)", urlOut, idOut)
	}

	urlOut, idOut, err = NormalizeCandidateInput("-tJYN-eG1zk")
	if err != nil {
		t.Fatalf("unexpected error for leading-dash 11-char YouTube ID: %v", err)
	}
	if urlOut != "https://www.youtube.com/watch?v=-tJYN-eG1zk" || idOut != "-tJYN-eG1zk" {
		t.Fatalf("got (%q, %q)", urlOut, idOut)
	}

	for _, bad := range []string{"", "file:///etc/passwd", "-evil-flag", "--flag12345", "https://example.com/with spaces", "http:///missing-host"} {
		if _, _, err := NormalizeCandidateInput(bad); !errors.Is(err, ErrInvalidCandidateURL) {
			t.Fatalf("expected ErrInvalidCandidateURL for %q, got %v", bad, err)
		}
	}
}
