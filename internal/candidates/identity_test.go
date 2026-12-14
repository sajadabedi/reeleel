package candidates

import (
	"errors"
	"testing"

	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

func TestIdentifyTrailerProvidersAndNormalization(t *testing.T) {
	t.Run("youtube preserves case sensitivity across URL variants", func(t *testing.T) {
		variants := []string{
			"8g18jFHCLXk",
			"https://www.youtube.com/watch?v=8g18jFHCLXk&feature=share",
			"https://youtu.be/8g18jFHCLXk?si=tracking",
			"https://m.youtube.com/embed/8g18jFHCLXk",
		}
		for _, raw := range variants {
			got, err := IdentifyTrailer(raw)
			if err != nil {
				t.Fatalf("IdentifyTrailer(%q) failed: %v", raw, err)
			}
			if got.Provider != "youtube" || got.VideoID != "8g18jFHCLXk" || got.YouTubeID != "8g18jFHCLXk" ||
				got.CanonicalKey != "youtube:8g18jFHCLXk" || got.FileToken != "youtube-8g18jFHCLXk" ||
				got.NormalizedURL != "https://www.youtube.com/watch?v=8g18jFHCLXk" {
				t.Fatalf("IdentifyTrailer(%q) = %+v", raw, got)
			}
		}

		// Case-distinct 11-char YouTube IDs must not collide.
		other, err := IdentifyTrailer("https://www.youtube.com/watch?v=8g18jfhclxk")
		if err != nil {
			t.Fatal(err)
		}
		if other.CanonicalKey == "youtube:8g18jFHCLXk" || other.FileToken == "youtube-8g18jFHCLXk" {
			t.Fatalf("expected case-sensitive YouTube identity, got %+v", other)
		}
	})

	t.Run("vimeo URL variants deduplicate and preserve unlisted hash", func(t *testing.T) {
		variants := []string{
			"https://vimeo.com/1084537",
			"https://www.vimeo.com/channels/staffpicks/1084537",
			"https://player.vimeo.com/video/1084537",
			"https://vimeo.com/ondemand/movie/1084537",
			"https://vimeo.com/manage/videos/1084537",
		}
		for _, raw := range variants {
			got, err := IdentifyTrailer(raw)
			if err != nil {
				t.Fatalf("IdentifyTrailer(%q) failed: %v", raw, err)
			}
			if got.Provider != "vimeo" || got.VideoID != "1084537" || got.YouTubeID != "" ||
				got.CanonicalKey != "vimeo:1084537" || got.FileToken != "vimeo-1084537" ||
				got.NormalizedURL != "https://vimeo.com/1084537" {
				t.Fatalf("IdentifyTrailer(%q) = %+v", raw, got)
			}
		}

		unlistedQuery, err := IdentifyTrailer("https://player.vimeo.com/video/1084537?h=abc123def")
		if err != nil {
			t.Fatal(err)
		}
		if unlistedQuery.CanonicalKey != "vimeo:1084537" || unlistedQuery.NormalizedURL != "https://vimeo.com/1084537?h=abc123def" {
			t.Fatalf("expected unlisted query hash preserved: %+v", unlistedQuery)
		}

		unlistedPath, err := IdentifyTrailer("https://vimeo.com/1084537/abc123def")
		if err != nil {
			t.Fatal(err)
		}
		if unlistedPath.CanonicalKey != "vimeo:1084537" || unlistedPath.NormalizedURL != "https://vimeo.com/1084537/abc123def" {
			t.Fatalf("expected unlisted path hash preserved: %+v", unlistedPath)
		}

		for _, raw := range []string{
			"https://player.vimeo.com/video/1084537/abc123def",
			"https://vimeo.com/manage/videos/1084537/abc123def",
		} {
			got, err := IdentifyTrailer(raw)
			if err != nil {
				t.Fatalf("IdentifyTrailer(%q) failed: %v", raw, err)
			}
			if got.CanonicalKey != "vimeo:1084537" || got.NormalizedURL != "https://vimeo.com/1084537/abc123def" {
				t.Fatalf("IdentifyTrailer(%q) expected unlisted hash preserved, got %+v", raw, got)
			}
		}
	})

	t.Run("dailymotion URL variants", func(t *testing.T) {
		variants := []string{
			"https://www.dailymotion.com/video/x8abcde",
			"https://www.dailymotion.com/video/x8abcde_official-trailer",
			"https://www.dailymotion.com/embed/video/X8ABCDE",
			"https://dai.ly/x8abcde",
		}
		for _, raw := range variants {
			got, err := IdentifyTrailer(raw)
			if err != nil {
				t.Fatalf("IdentifyTrailer(%q) failed: %v", raw, err)
			}
			if got.Provider != "dailymotion" || got.VideoID != "x8abcde" ||
				got.CanonicalKey != "dailymotion:x8abcde" || got.FileToken != "dailymotion-x8abcde" {
				t.Fatalf("IdentifyTrailer(%q) = %+v", raw, got)
			}
		}
	})

	t.Run("imdb URL variants", func(t *testing.T) {
		variants := []string{
			"https://www.imdb.com/video/vi123456789/",
			"https://m.imdb.com/videoplayer/VI123456789?ref_=tt_ov_vi",
		}
		for _, raw := range variants {
			got, err := IdentifyTrailer(raw)
			if err != nil {
				t.Fatalf("IdentifyTrailer(%q) failed: %v", raw, err)
			}
			if got.Provider != "imdb" || got.VideoID != "vi123456789" ||
				got.CanonicalKey != "imdb:vi123456789" || got.FileToken != "imdb-vi123456789" {
				t.Fatalf("IdentifyTrailer(%q) = %+v", raw, got)
			}
		}
	})

	t.Run("generic HTTP(S) URL canonicalizes scheme, host, default port, tracking params, and trailing slash", func(t *testing.T) {
		a, err := IdentifyTrailer("HTTPS://Download.Blender.Org:443/durian/trailer/sintel_trailer-720p.mp4/?b=2&utm_source=jf&a=1&si=x&feature=y#frag")
		if err != nil {
			t.Fatal(err)
		}
		b, err := IdentifyTrailer("https://download.blender.org/durian/trailer/sintel_trailer-720p.mp4?a=1&b=2")
		if err != nil {
			t.Fatal(err)
		}
		if a.Provider != "url" || a.CanonicalKey != b.CanonicalKey || a.FileToken != b.FileToken || len(a.VideoID) != 12 {
			t.Fatalf("expected identical canonical generic URL identity, got a=%+v b=%+v", a, b)
		}

		c, err := IdentifyTrailer("https://download.blender.org/durian/trailer/sintel_trailer-1080p.mp4")
		if err != nil {
			t.Fatal(err)
		}
		if c.CanonicalKey == a.CanonicalKey || c.FileToken == a.FileToken {
			t.Fatalf("expected distinct generic URLs to have distinct identities, got %+v vs %+v", a, c)
		}

		encA, err := IdentifyTrailer("https://example.com/a%2Fb/")
		if err != nil {
			t.Fatal(err)
		}
		encB, err := IdentifyTrailer("https://example.com/a%2Fb")
		if err != nil {
			t.Fatal(err)
		}
		if encA.CanonicalKey != encB.CanonicalKey || encA.FileToken != encB.FileToken {
			t.Fatalf("expected percent-encoded trailing slash canonicalized identically: %+v vs %+v", encA, encB)
		}
	})

	t.Run("rejects invalid inputs", func(t *testing.T) {
		for _, bad := range []string{"", "file:///tmp/t.mp4", "-flag", "https://example.com/a b", "http:///nohost"} {
			if _, err := IdentifyTrailer(bad); !errors.Is(err, ErrInvalidCandidateURL) {
				t.Fatalf("IdentifyTrailer(%q) expected ErrInvalidCandidateURL, got %v", bad, err)
			}
		}
	})
}

func TestDeduplicateRemoteTrailers(t *testing.T) {
	in := []jellyfin.RemoteTrailer{
		{Name: "", Url: "https://youtu.be/8g18jFHCLXk?si=123"},
		{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"},
		{Name: "Bad URL", Url: "ftp://example.com/bad.mp4"},
		{Name: "Teaser Trailer", Url: "https://player.vimeo.com/video/1084537"},
		{Name: "Teaser Mirror", Url: "https://vimeo.com/manage/videos/1084537/unlisted99"},
		{Name: "Direct Clip", Url: "https://download.blender.org/durian/trailer/sintel_trailer-720p.mp4"},
	}

	got := DeduplicateRemoteTrailers(in)
	if len(got) != 3 {
		t.Fatalf("expected 3 deduplicated trailers, got %d: %+v", len(got), got)
	}
	if got[0].Identity.CanonicalKey != "youtube:8g18jFHCLXk" || got[0].Name != "Official Trailer" {
		t.Fatalf("expected first candidate to merge non-empty name from duplicate, got %+v", got[0])
	}
	if got[1].Identity.CanonicalKey != "vimeo:1084537" || got[1].Name != "Teaser Trailer" || got[1].Identity.NormalizedURL != "https://vimeo.com/1084537/unlisted99" {
		t.Fatalf("expected second candidate to keep first non-empty name and upgrade to unlisted hash URL, got %+v", got[1])
	}
	if got[2].Identity.Provider != "url" || got[2].Name != "Direct Clip" {
		t.Fatalf("expected third generic URL candidate, got %+v", got[2])
	}
}
