package library

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveMediaDir(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	outsideDir := filepath.Join(tmp, "outside")
	movieDir := filepath.Join(mediaRoot, "Movies", "Inception (2010)")
	movieFile := filepath.Join(movieDir, "Inception (2010).mkv")
	seriesDir := filepath.Join(mediaRoot, "Shows", "Severance (2022)")

	for _, dir := range []string{movieDir, seriesDir, outsideDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(movieFile, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	escapedLink := filepath.Join(mediaRoot, "Movies", "EscapedLink")
	if err := os.Symlink(outsideDir, escapedLink); err != nil {
		t.Fatal(err)
	}

	resolvedRoot, err := filepath.EvalSymlinks(mediaRoot)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("movie file path resolves to parent directory", func(t *testing.T) {
		got, err := ResolveMediaDir(mediaRoot, "Movie", movieFile)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Join(resolvedRoot, "Movies", "Inception (2010)")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("movie directory path resolves directly", func(t *testing.T) {
		got, err := ResolveMediaDir(mediaRoot, "Movie", movieDir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Join(resolvedRoot, "Movies", "Inception (2010)")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("series path resolves directly", func(t *testing.T) {
		got, err := ResolveMediaDir(mediaRoot, "Series", seriesDir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Join(resolvedRoot, "Shows", "Severance (2022)")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("episode rejected", func(t *testing.T) {
		_, err := ResolveMediaDir(mediaRoot, "Episode", filepath.Join(seriesDir, "S01E01.mkv"))
		if !errors.Is(err, ErrUnsupportedItemType) {
			t.Fatalf("expected ErrUnsupportedItemType, got %v", err)
		}
	})

	t.Run("traversal path rejected", func(t *testing.T) {
		_, err := ResolveMediaDir(mediaRoot, "Movie", filepath.Join(mediaRoot, "..", "outside", "movie.mkv"))
		if !errors.Is(err, ErrPathOutsideRoot) {
			t.Fatalf("expected ErrPathOutsideRoot, got %v", err)
		}
	})

	t.Run("media root itself rejected", func(t *testing.T) {
		_, err := ResolveMediaDir(mediaRoot, "Series", mediaRoot)
		if !errors.Is(err, ErrPathOutsideRoot) {
			t.Fatalf("expected ErrPathOutsideRoot, got %v", err)
		}
	})

	t.Run("symlink escaping media root rejected", func(t *testing.T) {
		_, err := ResolveMediaDir(mediaRoot, "Series", escapedLink)
		if !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape, got %v", err)
		}
	})
}

func TestValidateTrailerDestinationRejectsSymlinkEscape(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	outsideDir := filepath.Join(tmp, "outside")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")

	for _, dir := range []string{movieDir, outsideDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink(outsideDir, filepath.Join(movieDir, "trailers")); err != nil {
		t.Fatal(err)
	}

	_, _, err := ValidateTrailerDestination(mediaRoot, movieDir, "trailers", "Official Trailer.mp4")
	if !errors.Is(err, ErrSymlinkEscape) {
		t.Fatalf("expected ErrSymlinkEscape when trailers dir is symlink, got %v", err)
	}
}
