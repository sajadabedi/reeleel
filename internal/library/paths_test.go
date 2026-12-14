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
	seasonDir := filepath.Join(seriesDir, "Season 01")
	episodeFile := filepath.Join(seasonDir, "Severance - S01E01.mkv")

	for _, dir := range []string{movieDir, seasonDir, outsideDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(movieFile, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(episodeFile, []byte("episode"), 0o644); err != nil {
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

	t.Run("season path resolves directly and rejects file path", func(t *testing.T) {
		got, err := ResolveMediaDir(mediaRoot, "Season", seasonDir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := filepath.Join(resolvedRoot, "Shows", "Severance (2022)", "Season 01")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if _, err := ResolveMediaDir(mediaRoot, "Season", episodeFile); !errors.Is(err, ErrMediaDirMissing) {
			t.Fatalf("expected ErrMediaDirMissing for file path, got %v", err)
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

func TestValidateInlineTrailerMoveAndCaseReuse(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	outsideDir := filepath.Join(tmp, "outside")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	existingCapDir := filepath.Join(movieDir, "Trailers")
	for _, dir := range []string{existingCapDir, outsideDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	resolvedRoot, err := filepath.EvalSymlinks(mediaRoot)
	if err != nil {
		t.Fatal(err)
	}
	resolvedMovieDir, err := filepath.EvalSymlinks(movieDir)
	if err != nil {
		t.Fatal(err)
	}

	inlineFile := filepath.Join(movieDir, "Dune (2021)-trailer.mkv")
	if err := os.WriteFile(inlineFile, []byte("trailer"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("reuses existing Trailers directory casing", func(t *testing.T) {
		dirName := ResolveExistingTrailerDirName(resolvedMovieDir, "trailers")
		if dirName != "Trailers" {
			t.Fatalf("expected existing directory casing Trailers, got %q", dirName)
		}
		trailerDir, dstPath, err := ValidateInlineTrailerMove(mediaRoot, movieDir, inlineFile, "trailers", "Dune (2021)-trailer.mkv")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		wantDir := filepath.Join(resolvedRoot, "Movies", "Dune (2021)", "Trailers")
		if trailerDir != wantDir || dstPath != filepath.Join(wantDir, "Dune (2021)-trailer.mkv") {
			t.Fatalf("unexpected paths: trailerDir=%q dstPath=%q", trailerDir, dstPath)
		}
		entries, err := os.ReadDir(resolvedMovieDir)
		if err != nil {
			t.Fatal(err)
		}
		var trailerDirs []string
		for _, e := range entries {
			if e.IsDir() {
				trailerDirs = append(trailerDirs, e.Name())
			}
		}
		if len(trailerDirs) != 1 || trailerDirs[0] != "Trailers" {
			t.Fatalf("expected single Trailers dir on disk, got %v", trailerDirs)
		}
	})

	t.Run("detects existing destination conflict", func(t *testing.T) {
		existingDst := filepath.Join(existingCapDir, "Dune (2021)-trailer.mkv")
		if err := os.WriteFile(existingDst, []byte("existing"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err := ValidateInlineTrailerMove(mediaRoot, movieDir, inlineFile, "trailers", "Dune (2021)-trailer.mkv")
		if !errors.Is(err, ErrDestinationExists) {
			t.Fatalf("expected ErrDestinationExists, got %v", err)
		}
	})

	t.Run("rejects symlinked source file", func(t *testing.T) {
		targetOutside := filepath.Join(outsideDir, "secret.mkv")
		if err := os.WriteFile(targetOutside, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		symSrc := filepath.Join(movieDir, "symlink-trailer.mkv")
		if err := os.Symlink(targetOutside, symSrc); err != nil {
			t.Fatal(err)
		}
		_, _, err := ValidateInlineTrailerMove(mediaRoot, movieDir, symSrc, "trailers", "symlink-trailer.mkv")
		if !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape for symlinked source, got %v", err)
		}
	})

	t.Run("rejects symlinked trailer directory", func(t *testing.T) {
		symMovieDir := filepath.Join(mediaRoot, "Movies", "SymDir (2021)")
		if err := os.MkdirAll(symMovieDir, 0o755); err != nil {
			t.Fatal(err)
		}
		symInline := filepath.Join(symMovieDir, "SymDir (2021)-trailer.mkv")
		if err := os.WriteFile(symInline, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(symMovieDir, "Trailers")); err != nil {
			t.Fatal(err)
		}
		_, _, err := ValidateInlineTrailerMove(mediaRoot, symMovieDir, symInline, "trailers", "SymDir (2021)-trailer.mkv")
		if !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape for symlinked Trailers dir, got %v", err)
		}
	})

	t.Run("rejects source outside mediaDir or mediaRoot", func(t *testing.T) {
		outsideSrc := filepath.Join(outsideDir, "outside-trailer.mkv")
		if err := os.WriteFile(outsideSrc, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, err := ValidateInlineTrailerMove(mediaRoot, movieDir, outsideSrc, "trailers", "outside-trailer.mkv")
		if !errors.Is(err, ErrPathOutsideRoot) {
			t.Fatalf("expected ErrPathOutsideRoot for outside source, got %v", err)
		}
	})
}
