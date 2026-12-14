package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
