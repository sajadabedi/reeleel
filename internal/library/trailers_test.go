package library

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
		filepath.Join(movieDir, "Alien (1979).mkv"),              // main feature, not a trailer
		filepath.Join(movieDir, "Alien (1979)-trailer.MP4"),      // dash suffix, upper ext
		filepath.Join(movieDir, "Alien (1979).Trailer.mkv"),      // dot suffix
		filepath.Join(movieDir, "Alien (1979)_trailer2.webm"),    // underscore suffix + digit
		filepath.Join(movieDir, "Alien (1979) trailer.m4v"),      // space suffix
		filepath.Join(movieDir, "trailer.mov"),                   // bare trailer
		filepath.Join(movieDir, ".reeleel-tmp-abc-trailer.mp4"),  // temp file ignored
		filepath.Join(movieDir, "Alien (1979)-trailer.mp4.part"), // partial file ignored
		filepath.Join(trailersDir, "Official Trailer.mp4"),       // inside trailers dir
		filepath.Join(trailersDir, "teaser.MKV"),                 // inside trailers dir
		filepath.Join(trailersDir, ".reeleel-tmp-123.mp4"),       // hidden temp file ignored
		filepath.Join(trailersDir, "poster.jpg"),                 // non-video ignored
		filepath.Join(trailersDir, "Official Trailer.mp4.part"),  // partial file ignored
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

func TestExtractAndBuildTrailerFilename(t *testing.T) {
	t.Run("extracts known provider tokens only", func(t *testing.T) {
		valid := []struct {
			name string
			want string
		}{
			{"Official Trailer [youtube-8g18jFHCLXk].mp4", "youtube-8g18jFHCLXk"},
			{"Teaser [vimeo-1084537].mkv", "vimeo-1084537"},
			{"Trailer [dailymotion-x8abcde].webm", "dailymotion-x8abcde"},
			{"Trailer [dailymotion-X8ABCDE].webm", "dailymotion-x8abcde"},
			{"IMDb Clip [imdb-vi123456789].mp4", "imdb-vi123456789"},
			{"Direct [url-0123456789ab].mp4", "url-0123456789ab"},
		}
		for _, tc := range valid {
			got, ok := ExtractTrailerFileToken(tc.name)
			if !ok || got != tc.want {
				t.Fatalf("ExtractTrailerFileToken(%q) = (%q, %v), want (%q, true)", tc.name, got, ok, tc.want)
			}
		}

		for _, invalid := range []string{
			"Official Trailer.mp4",
			"Official Trailer [1080p].mp4",
			"Official Trailer [HD].mkv",
			"Official Trailer [youtube-short].mp4",
			"Official Trailer [youtube-8g18jFHCLXk] extra.mp4",
		} {
			if got, ok := ExtractTrailerFileToken(invalid); ok {
				t.Fatalf("ExtractTrailerFileToken(%q) expected false, got %q", invalid, got)
			}
		}
	})

	t.Run("builds safe unique filenames in all mode and preserves default in best mode", func(t *testing.T) {
		if got := BuildTrailerFilename("Official Trailer.mp4", "Teaser Trailer", "youtube-8g18jFHCLXk", false); got != "Official Trailer.mp4" {
			t.Fatalf("expected default filename when allowMultiple=false, got %q", got)
		}
		if got := BuildTrailerFilename("Official Trailer.mp4", "Teaser Trailer", "", true); got != "Official Trailer.mp4" {
			t.Fatalf("expected default filename when token is empty, got %q", got)
		}

		gotSanitized := BuildTrailerFilename("Official Trailer.mp4", "Dune: Part Two / Trailer? *Official* [youtube-8g18jFHCLXk]", "youtube-8g18jFHCLXk", true)
		wantSanitized := "Dune - Part Two - Trailer Official [youtube-8g18jFHCLXk].mp4"
		if gotSanitized != wantSanitized {
			t.Fatalf("got %q, want %q", gotSanitized, wantSanitized)
		}

		gotFallback := BuildTrailerFilename("Official Trailer.mkv", ".. / ??", "vimeo-1084537", true)
		if gotFallback != "Official Trailer [vimeo-1084537].mkv" {
			t.Fatalf("expected fallback label with .mkv ext, got %q", gotFallback)
		}

		longName := "Very Long Trailer Title With Many Words And Characters That Exceeds Eighty Runes Easily For Testing"
		gotLong := BuildTrailerFilename("Official Trailer.mp4", longName, "youtube-abcdefghijk", true)
		root := t.TempDir()
		mDir := filepath.Join(root, "Movies", "Test")
		if err := os.MkdirAll(mDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ValidateTrailerDestination(root, mDir, "trailers", gotLong); err != nil {
			t.Fatalf("ValidateTrailerDestination(%q) failed: %v", gotLong, err)
		}
		if err := validateComponent(gotLong, "trailer filename"); err != nil {
			t.Fatalf("generated filename %q failed validateComponent: %v", gotLong, err)
		}
		if tok, ok := ExtractTrailerFileToken(gotLong); !ok || tok != "youtube-abcdefghijk" {
			t.Fatalf("expected truncated filename %q to preserve token, got (%q, %v)", gotLong, tok, ok)
		}

		// Multi-byte CJK/emoji titles must remain <= 255 UTF-8 bytes even with .mpeg/.webm room.
		cjkTitle := strings.Repeat("進撃の巨人公式予告編", 10) // 100 CJK runes = 300 bytes
		gotCJK := BuildTrailerFilename("Official Trailer.mp4", cjkTitle, "youtube-abcdefghijk", true)
		if len(gotCJK) > 255 {
			t.Fatalf("expected CJK filename <= 255 bytes, got %d bytes: %q", len(gotCJK), gotCJK)
		}
		if tok, ok := ExtractTrailerFileToken(gotCJK); !ok || tok != "youtube-abcdefghijk" {
			t.Fatalf("expected truncated CJK filename %q to preserve token, got (%q, %v)", gotCJK, tok, ok)
		}

		emojiTitle := strings.Repeat("🎬", 80) // 80 4-byte emoji = 320 bytes
		gotEmoji := BuildTrailerFilename("Official Trailer.mp4", emojiTitle, "dailymotion-x8abcde", true)
		if len(gotEmoji) > 255 {
			t.Fatalf("expected emoji filename <= 255 bytes, got %d bytes: %q", len(gotEmoji), gotEmoji)
		}
	})
}

func TestDetectInlineTrailersAndSidecars(t *testing.T) {
	tmp := t.TempDir()
	movieDir := filepath.Join(tmp, "Alien (1979)")
	trailersDir := filepath.Join(movieDir, "Trailers")
	if err := os.MkdirAll(trailersDir, 0o755); err != nil {
		t.Fatal(err)
	}

	inlineTrailer := filepath.Join(movieDir, "Alien (1979)-trailer.mkv")
	inlineTrailer2 := filepath.Join(movieDir, "Alien (1979)-trailer2.mp4")

	files := []string{
		filepath.Join(movieDir, "Alien (1979).mkv"),
		filepath.Join(movieDir, "Alien (1979).en.srt"),
		filepath.Join(movieDir, "Alien (1979).nfo"),
		filepath.Join(movieDir, "Alien (1979)-poster.jpg"),
		inlineTrailer,
		inlineTrailer2,
		filepath.Join(movieDir, "Alien (1979)-trailer.nfo"),
		filepath.Join(movieDir, "Alien (1979)-trailer.en.srt"),
		filepath.Join(movieDir, "Alien (1979)-trailer.en.forced.vtt"),
		filepath.Join(movieDir, "Alien (1979)-trailer-thumb.jpg"),
		filepath.Join(movieDir, "Alien (1979)-trailer-poster.png"),
		filepath.Join(movieDir, "Alien (1979)-trailer-thumb.srt"), // non-image with -thumb must not match
		filepath.Join(movieDir, "Alien (1979)-trailer2.srt"),      // belongs to trailer2, not trailer
		filepath.Join(movieDir, ".Alien (1979)-trailer.srt"),      // hidden ignored
		filepath.Join(movieDir, "Alien (1979)-trailer.mp4.part"),  // partial ignored
		filepath.Join(trailersDir, "Official Trailer.mp4"),        // inside Trailers dir, not inline
	}
	for _, f := range files {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	gotInline, err := DetectInlineTrailers(movieDir)
	if err != nil {
		t.Fatalf("DetectInlineTrailers error: %v", err)
	}
	wantInline := []string{
		inlineTrailer,
		inlineTrailer2,
	}
	if !reflect.DeepEqual(gotInline, wantInline) {
		t.Fatalf("DetectInlineTrailers mismatch:\n got: %v\nwant: %v", gotInline, wantInline)
	}

	gotSidecars, err := DetectTrailerSidecars(movieDir, inlineTrailer)
	if err != nil {
		t.Fatalf("DetectTrailerSidecars error: %v", err)
	}
	wantSidecars := []string{
		filepath.Join(movieDir, "Alien (1979)-trailer-poster.png"),
		filepath.Join(movieDir, "Alien (1979)-trailer-thumb.jpg"),
		filepath.Join(movieDir, "Alien (1979)-trailer.en.forced.vtt"),
		filepath.Join(movieDir, "Alien (1979)-trailer.en.srt"),
		filepath.Join(movieDir, "Alien (1979)-trailer.nfo"),
	}
	if !reflect.DeepEqual(gotSidecars, wantSidecars) {
		t.Fatalf("DetectTrailerSidecars mismatch:\n got: %v\nwant: %v", gotSidecars, wantSidecars)
	}
}

func TestDetectTrailerSidecarsLongerStemExclusionAndExactImages(t *testing.T) {
	tmp := t.TempDir()
	movieDir := filepath.Join(tmp, "Trailer Collision (2024)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}

	shortTrailer := filepath.Join(movieDir, "trailer.mp4")
	longTrailer := filepath.Join(movieDir, "trailer.teaser-trailer.mp4")
	for _, f := range []string{
		shortTrailer,
		longTrailer,
		filepath.Join(movieDir, "trailer.en.srt"),
		filepath.Join(movieDir, "trailer.jpg"),
		filepath.Join(movieDir, "trailer-fanart.jpg"),
		filepath.Join(movieDir, "trailer.teaser-trailer.en.srt"),
		filepath.Join(movieDir, "trailer.teaser-trailer-thumb.jpg"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	gotShort, err := DetectTrailerSidecars(movieDir, shortTrailer)
	if err != nil {
		t.Fatalf("DetectTrailerSidecars(short) error: %v", err)
	}
	wantShort := []string{
		filepath.Join(movieDir, "trailer-fanart.jpg"),
		filepath.Join(movieDir, "trailer.en.srt"),
		filepath.Join(movieDir, "trailer.jpg"),
	}
	if !reflect.DeepEqual(gotShort, wantShort) {
		t.Fatalf("short trailer claimed wrong sidecars:\n got: %v\nwant: %v", gotShort, wantShort)
	}

	gotLong, err := DetectTrailerSidecars(movieDir, longTrailer)
	if err != nil {
		t.Fatalf("DetectTrailerSidecars(long) error: %v", err)
	}
	wantLong := []string{
		filepath.Join(movieDir, "trailer.teaser-trailer-thumb.jpg"),
		filepath.Join(movieDir, "trailer.teaser-trailer.en.srt"),
	}
	if !reflect.DeepEqual(gotLong, wantLong) {
		t.Fatalf("long trailer sidecars mismatch:\n got: %v\nwant: %v", gotLong, wantLong)
	}
}
