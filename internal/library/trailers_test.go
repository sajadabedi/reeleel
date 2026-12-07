package library

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDetectLocalTrailers(t *testing.T) {
	tmp := t.TempDir()
	movieDir := filepath.Join(tmp, "Alien (1979)")
	trailersDir := filepath.Join(movieDir, "Trailers")
	if err := os.MkdirAll(trailersDir, 0o755); err != nil {
		t.Fatal(err)
	}

	files := []string{
		filepath.Join(movieDir, "Alien (1979).mkv"),                      // main feature, not a trailer
		filepath.Join(movieDir, "Alien (1979)-trailer.MP4"),              // dash suffix, upper ext
		filepath.Join(movieDir, "Alien (1979).Trailer.mkv"),              // dot suffix
		filepath.Join(movieDir, "Alien (1979)_trailer2.webm"),            // underscore suffix + digit
		filepath.Join(movieDir, "Alien (1979) trailer.m4v"),              // space suffix
		filepath.Join(movieDir, "trailer.mov"),                           // bare trailer
		filepath.Join(movieDir, ".reeleel-tmp-abc-trailer.mp4"),          // temp file ignored
		filepath.Join(movieDir, "Alien (1979)-trailer.mp4.part"),         // partial file ignored
		filepath.Join(trailersDir, "Official Trailer.mp4"),               // inside trailers dir
		filepath.Join(trailersDir, "teaser.MKV"),                         // inside trailers dir
		filepath.Join(trailersDir, ".reeleel-tmp-123.mp4"),               // hidden temp file ignored
		filepath.Join(trailersDir, "poster.jpg"),                         // non-video ignored
		filepath.Join(trailersDir, "Official Trailer.mp4.part"),          // partial file ignored
	}
	for _, f := range files {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := DetectLocalTrailers(movieDir, "trailers")
	if err != nil {
		t.Fatalf("DetectLocalTrailers error: %v", err)
	}

	want := []string{
		filepath.Join(movieDir, "Alien (1979) trailer.m4v"),
		filepath.Join(movieDir, "Alien (1979)-trailer.MP4"),
		filepath.Join(movieDir, "Alien (1979).Trailer.mkv"),
		filepath.Join(movieDir, "Alien (1979)_trailer2.webm"),
		filepath.Join(trailersDir, "Official Trailer.mp4"),
		filepath.Join(trailersDir, "teaser.MKV"),
		filepath.Join(movieDir, "trailer.mov"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DetectLocalTrailers mismatch:\n got: %v\nwant: %v", got, want)
	}
}
