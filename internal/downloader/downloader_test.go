package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
)

type fakeRunner struct {
	fn func(ctx context.Context, name string, args ...string) ([]byte, []byte, error)
}

func (f fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	return f.fn(ctx, name, args...)
}

func TestBuildYTDLPArgs(t *testing.T) {
	tmp := t.TempDir()
	cookies := filepath.Join(tmp, "cookies.txt")
	if err := os.WriteFile(cookies, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	argsWithCookies := buildYTDLPArgs(720, nil, false, cookies, nil, false, "/data/Movie/trailers/.reeleel-tmp-1.%(ext)s", "https://www.youtube.com/watch?v=8g18jFHCLXk")
	joined := strings.Join(argsWithCookies, " ")
	if !strings.Contains(joined, "res:720,vcodec:h264,acodec:aac") {
		t.Fatalf("missing 720p sort spec: %s", joined)
	}
	if !strings.Contains(joined, "bv*[height<=720]+ba/b[height<=720]/bv*+ba/b") {
		t.Fatalf("expected default format spec when no audio languages configured: %s", joined)
	}
	if !strings.Contains(joined, "--cookies "+cookies) {
		t.Fatalf("expected --cookies flag when file exists: %s", joined)
	}
	if !strings.Contains(joined, " -- https://www.youtube.com/watch?v=8g18jFHCLXk") {
		t.Fatalf("expected -- URL separator: %s", joined)
	}

	argsNoCookies := buildYTDLPArgs(1080, nil, false, filepath.Join(tmp, "missing.txt"), nil, false, "/out.%(ext)s", "https://example.com/v.mp4")
	if strings.Contains(strings.Join(argsNoCookies, " "), "--cookies") {
		t.Fatalf("did not expect --cookies when file is absent")
	}

	argsLang := buildYTDLPArgs(1080, []string{"de", "en"}, false, "", nil, false, "/out.%(ext)s", "https://www.youtube.com/watch?v=8g18jFHCLXk")
	joinedLang := strings.Join(argsLang, " ")
	wantLang := "bv*[height<=1080]+(ba[language=de]/ba[language^=de-]/ba[language=en]/ba[language^=en-]/ba)/b[height<=1080]/bv*+(ba[language=de]/ba[language^=de-]/ba[language=en]/ba[language^=en-]/ba)/b"
	if !strings.Contains(joinedLang, wantLang) {
		t.Fatalf("unexpected non-strict multi-audio format spec:\ngot:  %s\nwant: %s", joinedLang, wantLang)
	}

	argsRegionStrict := buildYTDLPArgs(1080, []string{"pt-BR", "en", "bad[tag]", "original"}, true, "", nil, false, "/out.%(ext)s", "https://www.youtube.com/watch?v=8g18jFHCLXk")
	joinedStrict := strings.Join(argsRegionStrict, " ")
	if strings.Contains(joinedStrict, "bad[tag]") || strings.Contains(joinedStrict, "original") {
		t.Fatalf("invalid or unresolved tag leaked into yt-dlp args: %s", joinedStrict)
	}
	if !strings.Contains(joinedStrict, "ba[language=pt-BR]/ba[language^=pt-BR-]/ba[language=pt-br]/ba[language^=pt-br-]/ba[language=pt]/ba[language^=pt-]") {
		t.Fatalf("missing region-aware audio filters: %s", joinedStrict)
	}
	if strings.Contains(joinedStrict, "/ba)") || strings.HasSuffix(joinedStrict, "/b") || strings.Contains(joinedStrict, "/b/") {
		t.Fatalf("strict mode must not include untagged audio/muxed fallback: %s", joinedStrict)
	}

	argsQuickJS := buildYTDLPArgs(1080, nil, false, "", []string{"quickjs"}, false, "/out.%(ext)s", "https://www.youtube.com/watch?v=8g18jFHCLXk")
	if !strings.Contains(strings.Join(argsQuickJS, " "), "--js-runtimes quickjs") {
		t.Fatalf("expected --js-runtimes quickjs in args: %v", argsQuickJS)
	}
	argsDisabledJS := buildYTDLPArgs(1080, nil, false, "", []string{"quickjs"}, true, "/out.%(ext)s", "https://www.youtube.com/watch?v=8g18jFHCLXk")
	joinedDisabled := strings.Join(argsDisabledJS, " ")
	if !strings.Contains(joinedDisabled, "--no-js-runtimes") || strings.Contains(joinedDisabled, "--js-runtimes ") {
		t.Fatalf("expected --no-js-runtimes without --js-runtimes, got: %v", argsDisabledJS)
	}
}

func TestDownloadAndValidateLifecycle(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	movieDir := filepath.Join(mediaRoot, "Movies", "Sintel (2010)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}

	validRunner := fakeRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				var outTpl string
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						outTpl = args[i+1]
					}
				}
				staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
				if err := os.WriteFile(staged, []byte("fake-mp4-bytes"), 0o644); err != nil {
					return nil, nil, err
				}
				return []byte(staged + "\n"), nil, nil
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"52.4","size":"14"},"streams":[{"codec_type":"video","codec_name":"h264","width":1280,"height":720},{"codec_type":"audio","codec_name":"aac","tags":{"language":"deu"}}]}`), nil, nil
			}
			return nil, nil, errors.New("unknown tool")
		},
	}

	dl := NewDownloader(validRunner, "yt-dlp", "ffprobe", config.NewRedactor())
	res, err := dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-1",
		CandidateURL:    "https://www.youtube.com/watch?v=8g18jFHCLXk",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		MaxHeight:       1080,
		CommandTimeout:  time.Minute,
		ProbeTimeout:    time.Second * 10,
	})
	if err != nil {
		t.Fatalf("DownloadAndValidate failed: %v", err)
	}

	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	wantPath := filepath.Join(resolvedMovieDir, "trailers", "Official Trailer.mp4")
	if res.FinalPath != wantPath {
		t.Fatalf("FinalPath = %q, want %q", res.FinalPath, wantPath)
	}
	if res.Width != 1280 || res.Height != 720 || res.VideoCodec != "h264" || res.AudioCodec != "aac" || res.AudioLanguage != "de" {
		t.Fatalf("unexpected probe metadata: %+v", res)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected final trailer file on disk: %v", err)
	}

	// Ensure staging temp files were cleaned up.
	entries, _ := os.ReadDir(filepath.Join(resolvedMovieDir, "trailers"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".reeleel-tmp-") {
			t.Fatalf("unexpected leftover temp file: %s", e.Name())
		}
	}

	// Non-forced attempt should not overwrite existing trailer.
	_, err = dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-2",
		CandidateURL:    "https://www.youtube.com/watch?v=8g18jFHCLXk",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		MaxHeight:       1080,
	})
	if !errors.Is(err, ErrLocalTrailerExists) {
		t.Fatalf("expected ErrLocalTrailerExists when force=false, got %v", err)
	}
}

func TestDownloadAndValidateAllowMultiplePreservesAndDeduplicates(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	movieDir := filepath.Join(mediaRoot, "Movies", "Sintel (2010)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-existing manual trailer beside media.
	manualPath := filepath.Join(movieDir, "Sintel (2010)-trailer.mp4")
	if err := os.WriteFile(manualPath, []byte("manual-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	validRunner := fakeRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				var outTpl string
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						outTpl = args[i+1]
					}
				}
				staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
				if err := os.WriteFile(staged, []byte("new-mp4-bytes"), 0o644); err != nil {
					return nil, nil, err
				}
				return []byte(staged + "\n"), nil, nil
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"52.4","size":"13"},"streams":[{"codec_type":"video","codec_name":"h264","width":1280,"height":720},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
			}
			return nil, nil, errors.New("unknown tool")
		},
	}

	dl := NewDownloader(validRunner, "yt-dlp", "ffprobe", config.NewRedactor())

	// 1. Downloading first remote trailer in AllowMultiple mode succeeds alongside manual trailer.
	res1, err := dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-m1",
		CandidateURL:    "https://www.youtube.com/watch?v=8g18jFHCLXk",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer [youtube-8g18jFHCLXk].mp4",
		AllowMultiple:   true,
		TrailerToken:    "youtube-8g18jFHCLXk",
		MaxHeight:       1080,
	})
	if err != nil {
		t.Fatalf("first multi-trailer download failed: %v", err)
	}

	// 2. Downloading second distinct trailer succeeds alongside manual + first remote trailer.
	res2, err := dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-m2",
		CandidateURL:    "https://vimeo.com/1084537",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Teaser [vimeo-1084537].mp4",
		AllowMultiple:   true,
		TrailerToken:    "vimeo-1084537",
		MaxHeight:       1080,
	})
	if err != nil {
		t.Fatalf("second multi-trailer download failed: %v", err)
	}
	if res1.FinalPath == res2.FinalPath {
		t.Fatalf("expected distinct output paths, got %q", res1.FinalPath)
	}
	if b, err := os.ReadFile(manualPath); err != nil || string(b) != "manual-bytes" {
		t.Fatalf("expected pre-existing manual trailer preserved, got err=%v content=%q", err, string(b))
	}

	// 3. Re-attempting same token even under a different filename without force=true is rejected.
	_, err = dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-dup",
		CandidateURL:    "https://youtu.be/8g18jFHCLXk",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Renamed Trailer [youtube-8g18jFHCLXk].mp4",
		AllowMultiple:   true,
		TrailerToken:    "youtube-8g18jFHCLXk",
		MaxHeight:       1080,
	})
	if !errors.Is(err, ErrLocalTrailerExists) {
		t.Fatalf("expected ErrLocalTrailerExists for duplicate token, got %v", err)
	}

	// 4. Re-attempting exact existing filename without token and force=false is rejected.
	_, err = dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-collision",
		CandidateURL:    "https://example.com/other.mp4",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Teaser [vimeo-1084537].mp4",
		AllowMultiple:   true,
		MaxHeight:       1080,
	})
	if !errors.Is(err, ErrLocalTrailerExists) {
		t.Fatalf("expected ErrLocalTrailerExists on path collision, got %v", err)
	}

	// 5. Force=true replaces only the targeted file while keeping the other trailers intact.
	_, err = dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-force",
		CandidateURL:    "https://www.youtube.com/watch?v=8g18jFHCLXk",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer [youtube-8g18jFHCLXk].mp4",
		AllowMultiple:   true,
		TrailerToken:    "youtube-8g18jFHCLXk",
		Force:           true,
		MaxHeight:       1080,
	})
	if err != nil {
		t.Fatalf("forced single-file replacement failed: %v", err)
	}
	for _, kept := range []string{manualPath, res2.FinalPath} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected sibling trailer %q preserved after forced replacement: %v", kept, err)
		}
	}
}

func TestDownloadAndValidateCleansTempOnInvalidFFprobe(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	movieDir := filepath.Join(mediaRoot, "Movies", "Broken (2020)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}

	badProbeRunner := fakeRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						staged := strings.ReplaceAll(args[i+1], "%(ext)s", "mp4")
						_ = os.WriteFile(staged, []byte("audio-only"), 0o644)
						return []byte(staged + "\n"), nil, nil
					}
				}
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"10.0"},"streams":[{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}

	dl := NewDownloader(badProbeRunner, "yt-dlp", "ffprobe", config.NewRedactor())
	_, err := dl.DownloadAndValidate(context.Background(), DownloadRequest{
		JobID:           "job-bad",
		CandidateURL:    "https://www.youtube.com/watch?v=8g18jFHCLXk",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		MaxHeight:       1080,
	})
	if err == nil || !strings.Contains(err.Error(), "no valid video stream") {
		t.Fatalf("expected ffprobe video stream validation error, got %v", err)
	}

	entries, _ := os.ReadDir(filepath.Join(movieDir, "trailers"))
	if len(entries) != 0 {
		t.Fatalf("expected temp files cleaned up after validation error, found %d files", len(entries))
	}
}

func TestDownloadReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("skipping permission test when running as root")
	}
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	movieDir := filepath.Join(mediaRoot, "Movies", "Locked (2021)")
	trailerDir := filepath.Join(movieDir, "trailers")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(trailerDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(trailerDir, 0o755) }()

	dl := NewDownloader(fakeRunner{}, "yt-dlp", "ffprobe", config.NewRedactor())
	_, err := dl.Stage(context.Background(), DownloadRequest{
		JobID:           "job-ro",
		CandidateURL:    "https://www.youtube.com/watch?v=8g18jFHCLXk",
		MediaRoot:       mediaRoot,
		MediaDir:        movieDir,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		MaxHeight:       1080,
	})
	if !errors.Is(err, ErrReadOnlyDestination) {
		t.Fatalf("expected ErrReadOnlyDestination, got %v", err)
	}
}

func TestValidateAndCommitFileMode(t *testing.T) {
	probeRunner := fakeRunner{
		fn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			return []byte(`{"format":{"duration":"120.5","size":"2048"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
		},
	}

	cases := []struct {
		name      string
		fileMode  os.FileMode
		skipChmod bool
		wantMode  os.FileMode
	}{
		{name: "default applies 0644", fileMode: 0, skipChmod: false, wantMode: 0o644},
		{name: "custom mode 0664", fileMode: 0o664, skipChmod: false, wantMode: 0o664},
		{name: "skip chmod preserves staged mode", fileMode: 0, skipChmod: true, wantMode: 0o600},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			mediaRoot := filepath.Join(tmp, "data")
			movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
			trailerDir := filepath.Join(movieDir, "trailers")
			if err := os.MkdirAll(trailerDir, 0o755); err != nil {
				t.Fatal(err)
			}
			stagedPath := filepath.Join(trailerDir, tempPrefix("job-mode")+".mp4")
			if err := os.WriteFile(stagedPath, []byte("fake-mp4-bytes"), 0o600); err != nil {
				t.Fatal(err)
			}

			dl := NewDownloader(probeRunner, "yt-dlp", "ffprobe", config.NewRedactor())
			res, err := dl.ValidateAndCommit(context.Background(), DownloadRequest{
				JobID:           "job-mode",
				MediaRoot:       mediaRoot,
				MediaDir:        movieDir,
				TrailerDirName:  "trailers",
				TrailerFilename: "Official Trailer.mp4",
				FileMode:        tc.fileMode,
				SkipChmod:       tc.skipChmod,
			}, &StagedDownload{TrailerDir: trailerDir, FilePath: stagedPath})
			if err != nil {
				t.Fatalf("ValidateAndCommit failed: %v", err)
			}
			info, err := os.Stat(res.FinalPath)
			if err != nil {
				t.Fatalf("stat final trailer: %v", err)
			}
			if got := info.Mode().Perm(); got != tc.wantMode {
				t.Fatalf("final file mode = %04o, want %04o", got, tc.wantMode)
			}
		})
	}
}
