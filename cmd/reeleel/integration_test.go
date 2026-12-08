package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/httpapi"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
	"github.com/sajadabedi/reeleel/internal/scanner"
	"github.com/sajadabedi/reeleel/internal/testutil"
)

func TestFullWorkflowIntegration(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	seriesDir := filepath.Join(mediaRoot, "Shows", "Severance (2022)")
	for _, d := range []string{movieDir, seriesDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(movieDir, "Dune (2021).mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatal(err)
	}

	const apiKey = "integration-jf-key"
	const svcToken = "integration-svc-token"

	mockJF := testutil.NewMockJellyfin(apiKey, []jellyfin.MediaItem{
		{
			Id:             "movie-1",
			Name:           "Dune",
			Type:           "Movie",
			ProductionYear: 2021,
			Path:           filepath.Join(movieDir, "Dune (2021).mkv"),
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "Dune Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"},
				{Name: "Dune Fan Reaction", Url: "https://www.youtube.com/watch?v=REACT123456"},
			},
		},
		{
			Id:             "series-1",
			Name:           "Severance",
			Type:           "Series",
			ProductionYear: 2022,
			Path:           seriesDir,
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "Severance Official Trailer", Url: "https://www.youtube.com/watch?v=xEQP4VVuyrY"},
			},
		},
	})
	defer mockJF.Close()

	cfg := config.Config{
		JellyfinURL:     mockJF.Server.URL,
		JellyfinAPIKey:  apiKey,
		MediaPath:       mediaRoot,
		ConfigPath:      configDir,
		ListenAddr:       "127.0.0.1:0",
		ServiceAPIToken:  svcToken,
		AutoDownloadMode: "off",
		Concurrency:      1,
		MaxHeight:       1080,
		DownloadDelay:   0,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		CommandTimeout:  time.Minute,
		ProbeTimeout:    15 * time.Second,
		TZ:              "UTC",
		Version:         "v0.1.0-test",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jfClient := jellyfin.NewClient(jellyfin.Options{
		BaseURL:  cfg.JellyfinURL,
		APIKey:   cfg.JellyfinAPIKey,
		Redactor: cfg.NewRedactor(),
	})

	runner := &testutil.FakeMediaRunner{
		ProbePayload: map[string]string{
			"https://www.youtube.com/watch?v=8g18jFHCLXk": `{"id":"8g18jFHCLXk","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":184,"language":"en","height":1080}`,
			"https://www.youtube.com/watch?v=REACT123456": `{"id":"REACT123456","title":"Dune Trailer Reaction","channel":"Reactor","duration":400,"language":"en","height":1080}`,
			"https://www.youtube.com/watch?v=xEQP4VVuyrY": `{"id":"xEQP4VVuyrY","title":"Severance Official Trailer","channel":"Apple TV","duration":145,"language":"en","height":1080}`,
		},
	}

	red := cfg.NewRedactor()
	disc := candidates.NewDiscoverer(candidates.NewProber(runner, "yt-dlp", "", red), nil)
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := jobs.NewManager(jobs.ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jfClient,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  20 * time.Millisecond,
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	sc := scanner.New(cfg, db, jfClient, mgr, red, nil)
	apiSrv := httpapi.NewServer(httpapi.ServerOptions{
		Config:           cfg,
		DB:               db,
		Jellyfin:         jfClient,
		Discoverer:       disc,
		Jobs:             mgr,
		Scanner:          sc,
		Redactor:         red,
		SkipBinaryChecks: true,
	})
	defer func() { _ = apiSrv.Shutdown(context.Background()) }()

	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	// 1. Trigger backfill scan queuing both Movie and Series.
	scanReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/scan", bytes.NewBufferString(`{"queue_missing":true}`))
	scanReq.Header.Set("Authorization", "Bearer "+svcToken)
	resp, err := http.DefaultClient.Do(scanReq)
	if err != nil {
		t.Fatal(err)
	}
	var scanSum scanner.ScanSummary
	if err := json.NewDecoder(resp.Body).Decode(&scanSum); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if scanSum.QueuedCount != 2 || scanSum.TotalItems != 2 {
		t.Fatalf("expected 2 queued items from backfill, got %+v", scanSum)
	}

	// 2. Wait for both jobs to complete and verify files + Jellyfin refreshes.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		counts, _ := db.GetJobCounts(ctx)
		if counts[database.JobStateCompleted] == 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	counts, _ := db.GetJobCounts(ctx)
	if counts[database.JobStateCompleted] != 2 {
		t.Fatalf("expected 2 completed jobs, got %+v", counts)
	}

	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	resolvedSeriesDir, _ := filepath.EvalSymlinks(seriesDir)
	for _, wantFile := range []string{
		filepath.Join(resolvedMovieDir, "trailers", "Official Trailer.mp4"),
		filepath.Join(resolvedSeriesDir, "trailers", "Official Trailer.mp4"),
	} {
		if _, statErr := os.Stat(wantFile); statErr != nil {
			t.Fatalf("expected placed trailer %q: %v", wantFile, statErr)
		}
	}

	refreshed := mockJF.RefreshedIDs()
	if len(refreshed) != 2 {
		t.Fatalf("expected 2 Jellyfin refresh calls, got %v", refreshed)
	}

	// 3. Second scan must be idempotent (0 missing, 0 queued).
	secondSum, err := sc.RunScan(ctx, scanner.ScanOptions{QueueMissing: true, Source: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	if secondSum.AlreadyPresentCount != 2 || secondSum.MissingCount != 0 || secondSum.QueuedCount != 0 {
		t.Fatalf("second scan was not idempotent: %+v", secondSum)
	}

	// 4. Verify webhook endpoint triggers scan cleanly.
	whReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/webhooks/jellyfin", bytes.NewBufferString(`{"NotificationType":"ItemAdded","Item":{"Id":"movie-1"}}`))
	whReq.Header.Set("Authorization", "Bearer "+svcToken)
	whResp, err := http.DefaultClient.Do(whReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = whResp.Body.Close()
	if whResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected webhook 202, got %d", whResp.StatusCode)
	}
	time.Sleep(50 * time.Millisecond)

	// Verify MediaBrowser auth header format was used on Jellyfin calls.
	authHeaders := mockJF.AuthHeaders()
	if len(authHeaders) == 0 || !strings.Contains(authHeaders[0], `MediaBrowser`) {
		t.Fatalf("expected MediaBrowser auth header, got %v", authHeaders)
	}
}
