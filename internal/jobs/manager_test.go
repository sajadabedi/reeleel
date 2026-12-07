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
		JellyfinURL:     "http://localhost:8096",
		JellyfinAPIKey:  "key",
		MediaPath:       mediaRoot,
		ConfigPath:      configDir,
		ListenAddr:      ":7890",
		Concurrency:     1,
		MaxHeight:       1080,
		DownloadDelay:   0,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		CommandTimeout:  time.Minute,
		ProbeTimeout:    10 * time.Second,
		TZ:              "UTC",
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
