package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/library"
)

type stubJF struct {
	mu          sync.Mutex
	items       map[string]jellyfin.MediaItem
	refreshedID []string
}

func (s *stubJF) GetItem(_ context.Context, itemID string) (*jellyfin.MediaItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[itemID]
	if !ok {
		return nil, jellyfin.ErrNotFound
	}
	return &it, nil
}

func (s *stubJF) RefreshItem(_ context.Context, itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshedID = append(s.refreshedID, itemID)
	return nil
}

type stubRunner struct {
	fn func(ctx context.Context, name string, args ...string) ([]byte, []byte, error)
}

func (s stubRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	return s.fn(ctx, name, args...)
}

func TestManagerExecutesJobSkipsExistingAndHandlesDeletedMedia(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movie1Dir := filepath.Join(mediaRoot, "Movies", "Sintel (2010)")
	movie2Dir := filepath.Join(mediaRoot, "Movies", "Manual (2022)")
	for _, d := range []string{movie1Dir, movie2Dir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Pre-populate manual trailer for movie2.
	if err := os.WriteFile(filepath.Join(movie2Dir, "Manual (2022)-trailer.mp4"), []byte("manual"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "key",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          ":7890",
		Concurrency:         1,
		MaxHeight:           1080,
		DownloadDelay:       0,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeBest,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        10 * time.Second,
		TZ:                  "UTC",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"mv-1": {
				Id:   "mv-1",
				Name: "Sintel",
				Type: "Movie",
				Path: filepath.Join(movie1Dir, "Sintel (2010).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Official Trailer", Url: "https://download.blender.org/durian/trailer/sintel_trailer-720p.mp4"},
				},
			},
			"mv-2": {
				Id:   "mv-2",
				Name: "Manual",
				Type: "Movie",
				Path: filepath.Join(movie2Dir, "Manual (2022).mkv"),
			},
			"mv-deleted": {
				Id:   "mv-deleted",
				Name: "Ghost",
				Type: "Movie",
				Path: filepath.Join(mediaRoot, "Movies", "Ghost (2025)", "Ghost (2025).mkv"),
			},
		},
	}

	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				for _, a := range args {
					if a == "--dump-single-json" {
						return []byte(`{"id":"sintel","title":"Sintel Official Trailer","duration":52,"height":720}`), nil, nil
					}
				}
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						staged := strings.ReplaceAll(args[i+1], "%(ext)s", "mp4")
						_ = os.WriteFile(staged, []byte("mp4-bytes"), 0o644)
						return []byte(staged + "\n"), nil, nil
					}
				}
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"52.2","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1280,"height":720},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}

	red := config.NewRedactor()
	disc := candidates.NewDiscoverer(candidates.NewProber(runner, "yt-dlp", "", red), nil)
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := NewManager(ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  20 * time.Millisecond,
		RetryPolicy: &RetryPolicy{
			TransientBaseDelay:   10 * time.Millisecond,
			TransientMaxAttempts: 2,
			RateLimitBaseDelay:   10 * time.Millisecond,
			RateLimitMaxAttempts: 2,
		},
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	// 1. Download mv-1.
	j1, err := mgr.Enqueue(ctx, EnqueueRequest{ItemID: "mv-1", ItemName: "Sintel", ItemType: "Movie"})
	if err != nil {
		t.Fatal(err)
	}
	// Duplicate enqueue while active must fail.
	if _, dupErr := mgr.Enqueue(ctx, EnqueueRequest{ItemID: "mv-1", ItemName: "Sintel", ItemType: "Movie"}); !errors.Is(dupErr, database.ErrActiveJobExists) {
		t.Fatalf("expected ErrActiveJobExists, got %v", dupErr)
	}
	waitForJobState(t, db, j1.ID, database.JobStateCompleted)

	// 2. mv-2 already has manual trailer; should complete without overwriting.
	j2, err := mgr.Enqueue(ctx, EnqueueRequest{ItemID: "mv-2", ItemName: "Manual", ItemType: "Movie", CandidateURL: "https://example.com/override.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	j2Final := waitForJobState(t, db, j2.ID, database.JobStateCompleted)
	if !strings.HasSuffix(j2Final.FinalMediaPath, "Manual (2022)-trailer.mp4") {
		t.Fatalf("expected existing manual trailer preserved, got %q", j2Final.FinalMediaPath)
	}

	// 3. mv-deleted directory missing -> permanent failure.
	j3, err := mgr.Enqueue(ctx, EnqueueRequest{ItemID: "mv-deleted", ItemName: "Ghost", ItemType: "Movie"})
	if err != nil {
		t.Fatal(err)
	}
	j3Final := waitForJobState(t, db, j3.ID, database.JobStateFailed)
	if j3Final.LastErrorClass != string(downloader.ErrorClassPermanent) {
		t.Fatalf("expected permanent error class, got %q", j3Final.LastErrorClass)
	}
}

func TestManagerLanguageSelectionAndStrictFailure(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	dubDir := filepath.Join(mediaRoot, "Movies", "Multi (2024)")
	missDir := filepath.Join(mediaRoot, "Movies", "EnglishOnly (2024)")
	for _, d := range []string{dubDir, missDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Config{
		JellyfinURL:           "http://localhost:8096",
		JellyfinAPIKey:        "key",
		MediaPath:             mediaRoot,
		ConfigPath:            configDir,
		ListenAddr:            ":7890",
		Concurrency:           1,
		MaxHeight:             1080,
		DownloadDelay:         0,
		TrailerDirName:        "trailers",
		TrailerFilename:       "Official Trailer.mp4",
		TrailerLanguages:      []string{"de"},
		TrailerLanguageStrict: true,
		CommandTimeout:        time.Minute,
		ProbeTimeout:          10 * time.Second,
		TZ:                    "UTC",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"mv-multi": {
				Id:   "mv-multi",
				Name: "Multi",
				Type: "Movie",
				Path: filepath.Join(dubDir, "Multi (2024).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=MULTIAUDIO1"},
				},
			},
			"mv-en": {
				Id:   "mv-en",
				Name: "EnglishOnly",
				Type: "Movie",
				Path: filepath.Join(missDir, "EnglishOnly (2024).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=ENGLISHONLY"},
				},
			},
		},
	}

	var downloadFormatArg string
	var mu sync.Mutex
	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				isProbe := false
				var outTpl string
				var formatArg string
				for i, a := range args {
					if a == "--dump-single-json" {
						isProbe = true
					}
					if a == "-f" && i+1 < len(args) {
						formatArg = args[i+1]
					}
					if a == "--output" && i+1 < len(args) {
						outTpl = args[i+1]
					}
				}
				target := args[len(args)-1]
				if isProbe {
					if strings.Contains(target, "MULTIAUDIO1") {
						return []byte(`{"id":"MULTIAUDIO1","title":"Multi Official Trailer","duration":120,"formats":[{"height":1080,"vcodec":"avc1","acodec":"none"},{"acodec":"mp4a","language":"en","format_note":"original"},{"acodec":"mp4a","language":"de-DE","format_note":"German"}]}`), nil, nil
					}
					return []byte(`{"id":"ENGLISHONLY","title":"EnglishOnly Official Trailer","duration":120,"language":"en","height":1080}`), nil, nil
				}
				mu.Lock()
				downloadFormatArg = formatArg
				mu.Unlock()
				staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
				_ = os.WriteFile(staged, []byte("mp4-bytes"), 0o644)
				return []byte(staged + "\n"), nil, nil
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"120.0","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac","tags":{"language":"deu"}}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}

	red := cfg.NewRedactor()
	disc := candidates.NewDiscovererWithOptions(candidates.DiscovererOptions{
		Prober:           candidates.NewProber(runner, "yt-dlp", "", red),
		DefaultLanguages: cfg.TrailerLanguages,
		DefaultStrict:    cfg.TrailerLanguageStrict,
	})
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := NewManager(ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  20 * time.Millisecond,
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	jMulti, err := mgr.Enqueue(ctx, EnqueueRequest{ItemID: "mv-multi", ItemName: "Multi", ItemType: "Movie"})
	if err != nil {
		t.Fatal(err)
	}
	waitForJobState(t, db, jMulti.ID, database.JobStateCompleted)

	mu.Lock()
	gotFmt := downloadFormatArg
	mu.Unlock()
	if !strings.Contains(gotFmt, "ba[language=de-DE]") || strings.Contains(gotFmt, "/ba)") {
		t.Fatalf("expected strict German audio selector for multi-audio download, got %q", gotFmt)
	}
	dlRec, err := db.GetDownloadedTrailer(ctx, "mv-multi")
	if err != nil || dlRec.Language != "de-DE" {
		t.Fatalf("expected downloaded trailer language de-DE, got %+v err=%v", dlRec, err)
	}

	jFail, err := mgr.Enqueue(ctx, EnqueueRequest{ItemID: "mv-en", ItemName: "EnglishOnly", ItemType: "Movie"})
	if err != nil {
		t.Fatal(err)
	}
	jFailFinal := waitForJobState(t, db, jFail.ID, database.JobStateFailed)
	if jFailFinal.LastErrorClass != string(downloader.ErrorClassPermanent) {
		t.Fatalf("expected permanent failure on strict language mismatch, got %q (%s)", jFailFinal.LastErrorClass, jFailFinal.LastError)
	}
}

func waitForJobState(t *testing.T, db *database.DB, jobID string, want database.JobState) *database.JobRecord {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		j, err := db.GetJob(context.Background(), jobID)
		if err == nil && j.State == want {
			return j
		}
		if err == nil && j.State.IsTerminal() && j.State != want {
			t.Fatalf("job %s reached unexpected terminal state %s (err=%s)", jobID, j.State, j.LastError)
		}
		time.Sleep(15 * time.Millisecond)
	}
	j, _ := db.GetJob(context.Background(), jobID)
	t.Fatalf("timed out waiting for job %s to reach %s (current=%+v)", jobID, want, j)
	return nil
}

func TestManagerAllModeMultiTrailerPacingFailureIsolationAndPreservation(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-existing manual trailer and token-tagged trailer on disk without DB provenance.
	manualPath := filepath.Join(movieDir, "Dune (2021)-trailer.mp4")
	if err := os.WriteFile(manualPath, []byte("manual-keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	trailerDir := filepath.Join(resolvedMovieDir, "trailers")
	if err := os.MkdirAll(trailerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	existingTaggedPath := filepath.Join(trailerDir, "Already Here [youtube-ALREADYHERE].mp4")
	if err := os.WriteFile(existingTaggedPath, []byte("already-here"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex

	cfg := config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "key",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          ":7890",
		Concurrency:         1,
		MaxHeight:           1080,
		DownloadDelay:       30 * time.Millisecond,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeAll,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        10 * time.Second,
		TZ:                  "UTC",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"mv-1": {
				Id:   "mv-1",
				Name: "Dune",
				Type: "Movie",
				Path: filepath.Join(movieDir, "Dune (2021).mkv"),
			},
		},
	}

	var ytDownloadStarts []time.Time
	var maxConcurrent int
	var activeConcurrent int
	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				mu.Lock()
				activeConcurrent++
				if activeConcurrent > maxConcurrent {
					maxConcurrent = activeConcurrent
				}
				mu.Unlock()
				defer func() {
					mu.Lock()
					activeConcurrent--
					mu.Unlock()
				}()

				target := args[len(args)-1]
				if strings.Contains(target, "youtube.com") {
					mu.Lock()
					ytDownloadStarts = append(ytDownloadStarts, time.Now())
					mu.Unlock()
				}
				if strings.Contains(target, "BROKENVIDEO") {
					return nil, []byte("ERROR: Video unavailable"), errors.New("exit status 1")
				}
				var outTpl string
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						outTpl = args[i+1]
					}
				}
				staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
				_ = os.WriteFile(staged, []byte("mp4-bytes"), 0o644)
				return []byte(staged + "\n"), nil, nil
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"120.0","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}
	red := config.NewRedactor()
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := NewManager(ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  10 * time.Millisecond,
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	// Queue 4 jobs for the same item: 2 valid YouTube, 1 permanent-fail YouTube, 1 already-on-disk YouTube.
	jValid1, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-1",
		ItemName:     "Dune",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=8g18jFHCLXk",
		TrailerName:  "Official Trailer",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	jFail, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-1",
		ItemName:     "Dune",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=BROKENVIDEO",
		TrailerName:  "Broken Trailer",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	jValid2, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-1",
		ItemName:     "Dune",
		ItemType:     "Movie",
		CandidateURL: "https://vimeo.com/1084537",
		TrailerName:  "Teaser Trailer",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	jValid3YT, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-1",
		ItemName:     "Dune",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=n9xhJrPXop4",
		TrailerName:  "Final Trailer",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	jSkipped, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-1",
		ItemName:     "Dune",
		ItemType:     "Movie",
		CandidateURL: "https://youtu.be/ALREADYHERE",
		TrailerName:  "Already Here",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}

	j1Done := waitForJobState(t, db, jValid1.ID, database.JobStateCompleted)
	jFailDone := waitForJobState(t, db, jFail.ID, database.JobStateFailed)
	j2Done := waitForJobState(t, db, jValid2.ID, database.JobStateCompleted)
	j3Done := waitForJobState(t, db, jValid3YT.ID, database.JobStateCompleted)
	jSkipDone := waitForJobState(t, db, jSkipped.ID, database.JobStateCompleted)

	if jFailDone.LastErrorClass != string(downloader.ErrorClassPermanent) {
		t.Fatalf("expected permanent failure on broken URL, got %+v", jFailDone)
	}
	if jSkipDone.FinalMediaPath != existingTaggedPath {
		t.Fatalf("expected token-tagged trailer skipped without overwrite, got %q", jSkipDone.FinalMediaPath)
	}
	if filepath.Base(j1Done.FinalMediaPath) != "Official Trailer [youtube-8g18jFHCLXk].mp4" {
		t.Fatalf("unexpected filename for j1: %q", j1Done.FinalMediaPath)
	}
	if filepath.Base(j2Done.FinalMediaPath) != "Teaser Trailer [vimeo-1084537].mp4" {
		t.Fatalf("unexpected filename for j2: %q", j2Done.FinalMediaPath)
	}
	if filepath.Base(j3Done.FinalMediaPath) != "Final Trailer [youtube-n9xhJrPXop4].mp4" {
		t.Fatalf("unexpected filename for j3: %q", j3Done.FinalMediaPath)
	}

	// Verify pre-existing manual trailer wasn't touched.
	if b, readErr := os.ReadFile(manualPath); readErr != nil || string(b) != "manual-keep" {
		t.Fatalf("manual trailer altered: err=%v data=%q", readErr, string(b))
	}

	// Verify concurrency=1 and pacing delay between YouTube attempts.
	mu.Lock()
	gotMaxConc := maxConcurrent
	gotYTStarts := append([]time.Time(nil), ytDownloadStarts...)
	mu.Unlock()
	if gotMaxConc != 1 {
		t.Fatalf("expected sequential concurrency=1, observed %d", gotMaxConc)
	}
	if len(gotYTStarts) != 3 {
		t.Fatalf("expected 3 YouTube download attempts (including broken one), got %d", len(gotYTStarts))
	}
	for i := 1; i < len(gotYTStarts); i++ {
		gap := gotYTStarts[i].Sub(gotYTStarts[i-1])
		if gap < 25*time.Millisecond {
			t.Fatalf("expected DownloadDelay pacing >= ~30ms between YouTube attempts, got gap %v at index %d", gap, i)
		}
	}

	// Verify DB recorded all 3 newly downloaded trailers and item local_trailers includes all 5 files.
	dlRows, err := db.ListDownloadedTrailers(ctx, "mv-1")
	if err != nil || len(dlRows) != 3 {
		t.Fatalf("expected 3 downloaded_trailers rows, got %+v err=%v", dlRows, err)
	}
	localFiles, err := library.DetectLocalTrailers(resolvedMovieDir, "trailers")
	if err != nil || len(localFiles) != 5 {
		t.Fatalf("expected 5 local trailer files (manual + pre-tagged + 3 new), got %v err=%v", localFiles, err)
	}

	jf.mu.Lock()
	refreshCount := len(jf.refreshedID)
	jf.mu.Unlock()
	if refreshCount != 3 {
		t.Fatalf("expected 3 Jellyfin refreshes (one per downloaded trailer), got %d", refreshCount)
	}
}

func TestManagerForceReplaceRemovesSupersededFileAndStaleProvenance(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "VimeoMovie (2022)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	trailerDir := filepath.Join(resolvedMovieDir, "trailers")
	if err := os.MkdirAll(trailerDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Simulate an existing v0.5.1 Official Trailer.mp4 migrated under url:https://vimeo.com/1084537
	// alongside an unrelated manual trailer that must stay preserved.
	legacyFile := filepath.Join(trailerDir, "Official Trailer.mp4")
	manualFile := filepath.Join(resolvedMovieDir, "VimeoMovie (2022)-trailer.mp4")
	if err := os.WriteFile(legacyFile, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manualFile, []byte("manual"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "key",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          ":7890",
		Concurrency:         1,
		MaxHeight:           1080,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeAll,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        10 * time.Second,
		TZ:                  "UTC",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.UpsertDownloadedTrailer(ctx, database.DownloadedTrailerRecord{
		JellyfinItemID: "mv-vm",
		TrailerKey:     "url:https://vimeo.com/1084537",
		Provider:       "url",
		CandidateURL:   "https://vimeo.com/1084537",
		FinalMediaPath: legacyFile,
	}); err != nil {
		t.Fatal(err)
	}

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"mv-vm": {
				Id:   "mv-vm",
				Name: "VimeoMovie",
				Type: "Movie",
				Path: filepath.Join(movieDir, "VimeoMovie (2022).mkv"),
			},
		},
	}

	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						staged := strings.ReplaceAll(args[i+1], "%(ext)s", "mp4")
						_ = os.WriteFile(staged, []byte("new-bytes"), 0o644)
						return []byte(staged + "\n"), nil, nil
					}
				}
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"90.0","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}

	red := config.NewRedactor()
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := NewManager(ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  10 * time.Millisecond,
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	job, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-vm",
		ItemName:     "VimeoMovie",
		ItemType:     "Movie",
		CandidateURL: "https://player.vimeo.com/video/1084537",
		TrailerName:  "Vimeo Trailer",
		DownloadMode: config.TrailerDownloadModeAll,
		Force:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := waitForJobState(t, db, job.ID, database.JobStateCompleted)
	if filepath.Base(done.FinalMediaPath) != "Vimeo Trailer [vimeo-1084537].mp4" {
		t.Fatalf("unexpected replaced path: %q", done.FinalMediaPath)
	}
	if _, err := os.Stat(legacyFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected superseded legacy file removed, stat err=%v", err)
	}
	if _, err := os.Stat(manualFile); err != nil {
		t.Fatalf("expected manual sibling trailer preserved, err=%v", err)
	}
	rows, err := db.ListDownloadedTrailers(ctx, "mv-vm")
	if err != nil || len(rows) != 1 || rows[0].TrailerKey != "vimeo:1084537" {
		t.Fatalf("expected only new vimeo:1084537 provenance row remaining, got %+v err=%v", rows, err)
	}
}

func newBotTestConfig(mediaRoot, configDir, mode, cookiesFile string, concurrency int) config.Config {
	return config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "key",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          ":7890",
		Concurrency:         concurrency,
		MaxHeight:           1080,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: mode,
		CookiesFile:         cookiesFile,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        10 * time.Second,
		TZ:                  "UTC",
	}
}

func waitForYouTubeBlocked(t *testing.T, mgr *Manager) RuntimeStatus {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := mgr.Status(); st.YouTubeBlocked {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for YouTubeBlocked status (got %+v)", mgr.Status())
	return RuntimeStatus{}
}

func TestManagerBotBlockGlobalPauseCanaryAndVimeoBypass(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	mvYT1 := filepath.Join(mediaRoot, "Movies", "MovieOne (2024)")
	mvYT2 := filepath.Join(mediaRoot, "Movies", "MovieTwo (2024)")
	mvYT3 := filepath.Join(mediaRoot, "Movies", "MovieThree (2024)")
	mvVM := filepath.Join(mediaRoot, "Movies", "VimeoOnly (2024)")
	for _, d := range []string{mvYT1, mvYT2, mvYT3, mvVM, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := newBotTestConfig(mediaRoot, configDir, config.TrailerDownloadModeAll, "", 2)

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"yt-1": {Id: "yt-1", Name: "MovieOne", Type: "Movie", Path: filepath.Join(mvYT1, "MovieOne (2024).mkv")},
			"yt-2": {Id: "yt-2", Name: "MovieTwo", Type: "Movie", Path: filepath.Join(mvYT2, "MovieTwo (2024).mkv")},
			"yt-3": {Id: "yt-3", Name: "MovieThree", Type: "Movie", Path: filepath.Join(mvYT3, "MovieThree (2024).mkv")},
			"vm-1": {Id: "vm-1", Name: "VimeoOnly", Type: "Movie", Path: filepath.Join(mvVM, "VimeoOnly (2024).mkv")},
		},
	}

	var blockYT atomic.Bool
	blockYT.Store(true)
	var gateCanary atomic.Bool
	canaryEntered := make(chan struct{}, 4)
	releaseCanary := make(chan struct{})
	var ytAttempts atomic.Int32
	var activeYTDLs atomic.Int32

	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				target := args[len(args)-1]
				if strings.Contains(target, "youtube.com") {
					activeYTDLs.Add(1)
					defer activeYTDLs.Add(-1)

					ytAttempts.Add(1)
					if blockYT.Load() {
						return nil, []byte("ERROR: [youtube] Sign in to confirm you’re not a bot. Use --cookies-from-browser or --cookies for the authentication."), errors.New("exit status 1")
					}
					if gateCanary.CompareAndSwap(true, false) {
						select {
						case canaryEntered <- struct{}{}:
						default:
						}
						<-releaseCanary
					}
				}

				var outTpl string
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						outTpl = args[i+1]
					}
				}
				staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
				_ = os.WriteFile(staged, []byte("mp4-bytes"), 0o644)
				return []byte(staged + "\n"), nil, nil
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"90.0","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}

	red := config.NewRedactor()
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := NewManager(ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  10 * time.Millisecond,
		RetryPolicy: &RetryPolicy{
			BotBlockCooldownFn: func(_ int) time.Duration { return 400 * time.Millisecond },
		},
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	// Enqueue one YT job first so it triggers the global bot block immediately.
	jYT1, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "yt-1",
		ItemName:     "MovieOne",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=AAAAAAAAA01",
		DownloadMode: config.TrailerDownloadModeAll,
		Priority:     PriorityHigh,
	})
	if err != nil {
		t.Fatal(err)
	}

	st := waitForYouTubeBlocked(t, mgr)
	if st.YouTubeBlockReason != string(downloader.ErrorClassBotBlocked) || st.CooldownUntil == nil {
		t.Fatalf("expected active bot-blocked status, got %+v", st)
	}

	// Queue two more YT jobs and one Vimeo job while YouTube is blocked.
	jYT2, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "yt-2",
		ItemName:     "MovieTwo",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=BBBBBBBBB02",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	jYT3, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "yt-3",
		ItemName:     "MovieThree",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=CCCCCCCCC03",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	jVM, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "vm-1",
		ItemName:     "VimeoOnly",
		ItemType:     "Movie",
		CandidateURL: "https://vimeo.com/1084537",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Vimeo job must complete during YouTube cooldown.
	waitForJobState(t, db, jVM.ID, database.JobStateCompleted)

	// YT jobs must stay queued with 0 attempts consumed and 0 failed jobs.
	for _, id := range []string{jYT1.ID, jYT2.ID, jYT3.ID} {
		rec, getErr := db.GetJob(ctx, id)
		if getErr != nil {
			t.Fatal(getErr)
		}
		if rec.State != database.JobStateQueued || rec.AttemptCount != 0 {
			t.Fatalf("expected queued job %s with attempt_count=0 during bot block, got state=%s attempts=%d", id, rec.State, rec.AttemptCount)
		}
	}
	counts, _ := db.GetJobCounts(ctx)
	if counts[database.JobStateFailed] != 0 {
		t.Fatalf("expected zero failed jobs during bot block, got %+v", counts)
	}

	// Allow post-cooldown canary to succeed and gate it to prove Concurrency=2 runs only 1 YT canary at a time.
	gateCanary.Store(true)
	blockYT.Store(false)

	select {
	case <-canaryEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-cooldown canary YouTube attempt")
	}

	time.Sleep(40 * time.Millisecond)
	if got := activeYTDLs.Load(); got != 1 {
		t.Fatalf("expected exactly 1 canary YouTube download in flight, got %d", got)
	}
	close(releaseCanary)

	// Canary clears block and all 3 YouTube jobs complete.
	waitForJobState(t, db, jYT1.ID, database.JobStateCompleted)
	waitForJobState(t, db, jYT2.ID, database.JobStateCompleted)
	waitForJobState(t, db, jYT3.ID, database.JobStateCompleted)

	after := mgr.Status()
	if after.YouTubeBlocked || after.RateLimitStreak != 0 || after.CooldownUntil != nil {
		t.Fatalf("expected YouTube backoff cleared after canary recovery, got %+v", after)
	}
	if ytAttempts.Load() < 4 {
		t.Fatalf("expected at least 4 YT attempts, got %d", ytAttempts.Load())
	}
}

func TestManagerDiscoveryBotBlockDoesNotPermanentFail(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	mvDir := filepath.Join(mediaRoot, "Movies", "DiscoverBlocked (2024)")
	for _, d := range []string{mvDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := newBotTestConfig(mediaRoot, configDir, config.TrailerDownloadModeBest, "", 1)

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"mv-disc": {
				Id:   "mv-disc",
				Name: "DiscoverBlocked",
				Type: "Movie",
				Path: filepath.Join(mvDir, "DiscoverBlocked (2024).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Trailer 1", Url: "https://www.youtube.com/watch?v=DISCAAA0001"},
					{Name: "Trailer 2", Url: "https://www.youtube.com/watch?v=DISCBBB0002"},
				},
			},
		},
	}

	var blockProbe atomic.Bool
	blockProbe.Store(true)
	var probeCalls atomic.Int32
	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				isProbe := false
				var outTpl string
				for i, a := range args {
					if a == "--dump-single-json" {
						isProbe = true
					}
					if a == "--output" && i+1 < len(args) {
						outTpl = args[i+1]
					}
				}
				if isProbe {
					probeCalls.Add(1)
					if blockProbe.Load() {
						return nil, []byte("ERROR: [youtube] Sign in to confirm you’re not a bot."), errors.New("exit status 1")
					}
					return []byte(`{"id":"DISCAAA0001","title":"DiscoverBlocked Official Trailer","duration":120,"language":"en","height":1080}`), nil, nil
				}
				staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
				_ = os.WriteFile(staged, []byte("mp4-bytes"), 0o644)
				return []byte(staged + "\n"), nil, nil
			}
			if name == "ffprobe" {
				return []byte(`{"format":{"duration":"120.0","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
			}
			return nil, nil, errors.New("unexpected")
		},
	}

	red := config.NewRedactor()
	disc := candidates.NewDiscoverer(candidates.NewProber(runner, "yt-dlp", "", red), nil)
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := NewManager(ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  10 * time.Millisecond,
		RetryPolicy: &RetryPolicy{
			BotBlockCooldownFn: func(_ int) time.Duration { return 300 * time.Millisecond },
		},
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	job, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-disc",
		ItemName:     "DiscoverBlocked",
		ItemType:     "Movie",
		DownloadMode: config.TrailerDownloadModeBest,
	})
	if err != nil {
		t.Fatal(err)
	}

	waitForYouTubeBlocked(t, mgr)
	if probeCalls.Load() != 1 {
		t.Fatalf("expected discovery to short-circuit after 1 YouTube probe, got %d", probeCalls.Load())
	}
	rec, err := db.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != database.JobStateQueued || rec.AttemptCount != 0 || rec.LastErrorClass != string(downloader.ErrorClassBotBlocked) {
		t.Fatalf("expected discovery job deferred cleanly as bot_blocked, got %+v", rec)
	}

	blockProbe.Store(false)
	waitForJobState(t, db, job.ID, database.JobStateCompleted)
}

func TestManagerPersistsAutoClearsAndResumesBackoff(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	mvDir := filepath.Join(mediaRoot, "Movies", "PersistMovie (2024)")
	for _, d := range []string{mvDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cookiesPath := filepath.Join(configDir, "cookies.txt")
	cfg := newBotTestConfig(mediaRoot, configDir, config.TrailerDownloadModeAll, cookiesPath, 1)

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"mv-p": {Id: "mv-p", Name: "PersistMovie", Type: "Movie", Path: filepath.Join(mvDir, "PersistMovie (2024).mkv")},
		},
	}
	var failBot atomic.Bool
	failBot.Store(true)
	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				if failBot.Load() {
					return nil, []byte("ERROR: Sign in to confirm you're not a bot"), errors.New("exit status 1")
				}
				var outTpl string
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						outTpl = args[i+1]
					}
				}
				staged := strings.ReplaceAll(outTpl, "%(ext)s", "mp4")
				_ = os.WriteFile(staged, []byte("mp4-bytes"), 0o644)
				return []byte(staged + "\n"), nil, nil
			}
			return []byte(`{"format":{"duration":"90.0","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
		},
	}

	red := config.NewRedactor()
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	policy := &RetryPolicy{
		BotBlockCooldownFn: func(_ int) time.Duration { return 10 * time.Minute },
	}
	newMgr := func(fp string) *Manager {
		m := NewManager(ManagerOptions{
			Config:               cfg,
			DB:                   db,
			Jellyfin:             jf,
			Downloader:           dl,
			Redactor:             red,
			PollEvery:            10 * time.Millisecond,
			RetryPolicy:          policy,
			JSRuntimeFingerprint: fp,
		})
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// 1. Trigger bot block and shut down manager.
	mgr1 := newMgr("auto||")
	job, err := mgr1.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-p",
		ItemName:     "PersistMovie",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=PERSIST0001",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForYouTubeBlocked(t, mgr1)
	_ = mgr1.Shutdown(context.Background())

	// 2. Restart with same runtime fingerprint and cookies: block must persist.
	mgr2 := newMgr("auto||")
	st2 := mgr2.Status()
	if !st2.YouTubeBlocked || st2.RateLimitStreak != 1 || st2.CooldownUntil == nil {
		t.Fatalf("expected persisted backoff restored after restart, got %+v", st2)
	}
	_ = mgr2.Shutdown(context.Background())

	// 3. Restart with upgraded JS runtime fingerprint: block must auto-clear and resume immediately.
	failBot.Store(false)
	mgr3 := newMgr("auto|quickjs-ng|0.18.0")
	defer func() { _ = mgr3.Shutdown(context.Background()) }()
	if mgr3.Status().YouTubeBlocked {
		t.Fatalf("expected persisted backoff auto-cleared on runtime change, got %+v", mgr3.Status())
	}
	waitForJobState(t, db, job.ID, database.JobStateCompleted)

	// 4. Trigger bot block again, then verify live cookies.txt creation clears immediately.
	failBot.Store(true)
	job2, err := mgr3.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-p",
		ItemName:     "PersistMovie",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=PERSIST0002",
		DownloadMode: config.TrailerDownloadModeAll,
		Force:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForYouTubeBlocked(t, mgr3)

	failBot.Store(false)
	if err := os.WriteFile(cookiesPath, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForJobState(t, db, job2.ID, database.JobStateCompleted)

	// 5. Trigger bot block a third time and verify ResumeYouTube clears it immediately.
	failBot.Store(true)
	job3, err := mgr3.Enqueue(ctx, EnqueueRequest{
		ItemID:       "mv-p",
		ItemName:     "PersistMovie",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=PERSIST0003",
		DownloadMode: config.TrailerDownloadModeAll,
		Force:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForYouTubeBlocked(t, mgr3)
	failBot.Store(false)
	resumed := mgr3.ResumeYouTube(ctx)
	if resumed.YouTubeBlocked || resumed.CooldownUntil != nil || resumed.RateLimitStreak != 0 {
		t.Fatalf("expected ResumeYouTube to clear backoff immediately, got %+v", resumed)
	}
	waitForJobState(t, db, job3.ID, database.JobStateCompleted)
}

func TestManagerPrivateVideoWithCookiesAdviceDoesNotPauseQueue(t *testing.T) {
	const privateErrMsg = "ERROR: [youtube] hQHpD5MHuM0: Private video. If the owner of this video has granted you access, please sign in. Use --cookies-from-browser or --cookies for the authentication."

	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	dirs := []string{
		filepath.Join(mediaRoot, "Movies", "PrivateAll (2024)"),
		filepath.Join(mediaRoot, "Movies", "PublicAll (2024)"),
		filepath.Join(mediaRoot, "Movies", "PrivateOnly (2024)"),
		filepath.Join(mediaRoot, "Movies", "RecoveredPriv (2024)"),
		filepath.Join(mediaRoot, "Movies", "RecoveredPub (2024)"),
		configDir,
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := newBotTestConfig(mediaRoot, configDir, config.TrailerDownloadModeAll, filepath.Join(configDir, "cookies.txt"), 1)
	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &stubJF{
		items: map[string]jellyfin.MediaItem{
			"priv-all": {Id: "priv-all", Name: "PrivateAll", Type: "Movie", Path: filepath.Join(dirs[0], "PrivateAll (2024).mkv")},
			"pub-all":  {Id: "pub-all", Name: "PublicAll", Type: "Movie", Path: filepath.Join(dirs[1], "PublicAll (2024).mkv")},
			"priv-only": {
				Id:             "priv-only",
				Name:           "PrivateOnly",
				Type:           "Movie",
				Path:           filepath.Join(dirs[2], "PrivateOnly (2024).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Private", Url: "https://www.youtube.com/watch?v=hQHpD5MHuM0"}},
			},
			"rec-priv": {Id: "rec-priv", Name: "RecoveredPriv", Type: "Movie", Path: filepath.Join(dirs[3], "RecoveredPriv (2024).mkv")},
			"rec-pub":  {Id: "rec-pub", Name: "RecoveredPub", Type: "Movie", Path: filepath.Join(dirs[4], "RecoveredPub (2024).mkv")},
		},
	}

	runner := stubRunner{
		fn: func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name == "yt-dlp" {
				if strings.Contains(args[len(args)-1], "hQHpD5MHuM0") {
					return nil, []byte(privateErrMsg), errors.New("exit status 1")
				}
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						staged := strings.ReplaceAll(args[i+1], "%(ext)s", "mp4")
						_ = os.WriteFile(staged, []byte("mp4-bytes"), 0o644)
						return []byte(staged + "\n"), nil, nil
					}
				}
			}
			return []byte(`{"format":{"duration":"120.0","size":"9"},"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}]}`), nil, nil
		},
	}

	red := config.NewRedactor()
	disc := candidates.NewDiscoverer(candidates.NewProber(runner, "yt-dlp", "", red), nil)
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	newMgr := func() *Manager {
		m := NewManager(ManagerOptions{
			Config:               cfg,
			DB:                   db,
			Jellyfin:             jf,
			Discoverer:           disc,
			Downloader:           dl,
			Redactor:             red,
			PollEvery:            10 * time.Millisecond,
			JSRuntimeFingerprint: "auto|quickjs-ng|0.18.0",
			RetryPolicy:          &RetryPolicy{BotBlockCooldownFn: func(_ int) time.Duration { return 10 * time.Minute }},
		})
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return m
	}

	mgr := newMgr()

	// 1. Direct download (all mode): private video fails permanently without pausing YouTube.
	jPrivAll, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID: "priv-all", ItemName: "PrivateAll", ItemType: "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=hQHpD5MHuM0",
		DownloadMode: config.TrailerDownloadModeAll, Priority: PriorityHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	jPubAll, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID: "pub-all", ItemName: "PublicAll", ItemType: "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=PUBL0000002",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := waitForJobState(t, db, jPrivAll.ID, database.JobStateFailed); rec.LastErrorClass != string(downloader.ErrorClassPermanent) {
		t.Fatalf("expected permanent error class for private video, got %+v", rec)
	}
	waitForJobState(t, db, jPubAll.ID, database.JobStateCompleted)

	// 2. Discovery (best mode): private-only item fails permanently without pausing YouTube.
	jPrivOnly, err := mgr.Enqueue(ctx, EnqueueRequest{
		ItemID: "priv-only", ItemName: "PrivateOnly", ItemType: "Movie",
		DownloadMode: config.TrailerDownloadModeBest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := waitForJobState(t, db, jPrivOnly.ID, database.JobStateFailed); rec.LastErrorClass != string(downloader.ErrorClassPermanent) {
		t.Fatalf("expected permanent error class for private-only discovery job, got %+v", rec)
	}
	if st := mgr.Status(); st.YouTubeBlocked || st.CooldownUntil != nil || st.RateLimitStreak != 0 {
		t.Fatalf("expected YouTube queue unpaused after private videos, got %+v", st)
	}
	_ = mgr.Shutdown(context.Background())

	// 3. Stale persisted false-positive bot_blocked state clears automatically on startup with identical fingerprints.
	now := time.Now().UTC()
	future := now.Add(10 * time.Minute)
	staleJSON, err := json.Marshal(persistedYouTubeBackoff{
		Blocked:              true,
		Reason:               string(downloader.ErrorClassBotBlocked),
		BlockedAt:            &now,
		CooldownUntil:        &future,
		Streak:               3,
		LastError:            "yt-dlp download failed: " + privateErrMsg,
		JSRuntimeFingerprint: "auto|quickjs-ng|0.18.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetScanMetadata(ctx, youtubeBackoffMetadataKey, string(staleJSON)); err != nil {
		t.Fatal(err)
	}
	jRecPriv, err := db.CreateJob(ctx, database.JobRecord{
		ID: newJobID(), JellyfinItemID: "rec-priv", ItemName: "RecoveredPriv", ItemType: "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=hQHpD5MHuM0", YouTubeVideoID: "hQHpD5MHuM0",
		TrailerKey: "youtube:hQHpD5MHuM0", DownloadMode: config.TrailerDownloadModeAll,
		Priority: PriorityHigh, NextAttemptAt: future,
		LastError: "yt-dlp download failed: " + privateErrMsg, LastErrorClass: string(downloader.ErrorClassBotBlocked),
	})
	if err != nil {
		t.Fatal(err)
	}
	jRecPub, err := db.CreateJob(ctx, database.JobRecord{
		ID: newJobID(), JellyfinItemID: "rec-pub", ItemName: "RecoveredPub", ItemType: "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=PUBL0000002", YouTubeVideoID: "PUBL0000002",
		TrailerKey: "youtube:PUBL0000002", DownloadMode: config.TrailerDownloadModeAll,
		NextAttemptAt: future, LastError: "deferred while youtube cooldown is active",
		LastErrorClass: string(downloader.ErrorClassBotBlocked),
	})
	if err != nil {
		t.Fatal(err)
	}

	mgr2 := newMgr()
	defer func() { _ = mgr2.Shutdown(context.Background()) }()

	if st2 := mgr2.Status(); st2.YouTubeBlocked || st2.CooldownUntil != nil || st2.RateLimitStreak != 0 {
		t.Fatalf("expected stale false-positive backoff auto-cleared on restart, got %+v", st2)
	}
	if rec := waitForJobState(t, db, jRecPriv.ID, database.JobStateFailed); rec.LastErrorClass != string(downloader.ErrorClassPermanent) {
		t.Fatalf("expected deferred private job to fail permanently after recovery, got %+v", rec)
	}
	waitForJobState(t, db, jRecPub.ID, database.JobStateCompleted)
}
