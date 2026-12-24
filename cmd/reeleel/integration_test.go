package main

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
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
	"github.com/sajadabedi/reeleel/internal/plex"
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
		JellyfinURL:         mockJF.Server.URL,
		JellyfinAPIKey:      apiKey,
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          "127.0.0.1:0",
		ServiceAPIToken:     svcToken,
		AutoDownloadMode:    "off",
		Concurrency:         1,
		MaxHeight:           1080,
		DownloadDelay:       0,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeBest,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        15 * time.Second,
		TZ:                  "UTC",
		Version:             "v0.1.0-test",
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

func TestSeasonTrailersWorkflowIntegration(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	seriesDir := filepath.Join(mediaRoot, "Shows", "Severance (2022)")
	s0Dir := filepath.Join(seriesDir, "Season 00")
	s1Dir := filepath.Join(seriesDir, "Season 01")
	s2Dir := filepath.Join(seriesDir, "Season 02")
	for _, d := range []string{movieDir, s0Dir, s1Dir, s2Dir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(movieDir, "Dune (2021).mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatal(err)
	}

	const apiKey = "season-jf-key"
	const svcToken = "season-svc-token"
	const tmdbKey = "season-tmdb-key"

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/tv/95396/season/1/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"name": "Season 1 Official Trailer", "key": "S1TR0000001", "site": "YouTube", "type": "Trailer", "official": true, "iso_639_1": "en", "size": 1080},
				},
			})
		case "/3/tv/95396/season/2/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"name": "Season 2 Official Trailer", "key": "S2TR0000002", "site": "YouTube", "type": "Trailer", "official": true, "iso_639_1": "en", "size": 1080},
				},
			})
		case "/3/tv/95396/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"name": "Severance Official Trailer", "key": "xEQP4VVuyrY", "site": "YouTube", "type": "Trailer", "official": true, "iso_639_1": "en", "size": 1080},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tmdbSrv.Close()

	mockJF := testutil.NewMockJellyfin(apiKey, []jellyfin.MediaItem{
		{
			Id:             "movie-1",
			Name:           "Dune",
			Type:           "Movie",
			ProductionYear: 2021,
			Path:           filepath.Join(movieDir, "Dune (2021).mkv"),
			RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Dune Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"}},
		},
		{
			Id:             "series-1",
			Name:           "Severance",
			Type:           "Series",
			ProductionYear: 2022,
			Path:           seriesDir,
			ProviderIds:    map[string]string{"Tmdb": "95396"},
			RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Severance Official Trailer", Url: "https://www.youtube.com/watch?v=xEQP4VVuyrY"}},
		},
		{
			Id:           "season-0",
			Name:         "Specials",
			Type:         "Season",
			SeriesId:     "series-1",
			SeriesName:   "Severance",
			IndexNumber:  intPtr(0),
			LocationType: "FileSystem",
			Path:         s0Dir,
		},
		{
			Id:           "season-1",
			Name:         "Season 1",
			Type:         "Season",
			SeriesId:     "series-1",
			SeriesName:   "Severance",
			IndexNumber:  intPtr(1),
			LocationType: "FileSystem",
			Path:         s1Dir,
		},
		{
			Id:           "season-2",
			Name:         "Season 2",
			Type:         "Season",
			SeriesId:     "series-1",
			SeriesName:   "Severance",
			IndexNumber:  intPtr(2),
			LocationType: "FileSystem",
			Path:         s2Dir,
		},
		{
			Id:           "season-virtual",
			Name:         "Season 3",
			Type:         "Season",
			SeriesId:     "series-1",
			SeriesName:   "Severance",
			IndexNumber:  intPtr(3),
			LocationType: "Virtual",
		},
	})
	defer mockJF.Close()

	cfg := config.Config{
		JellyfinURL:         mockJF.Server.URL,
		JellyfinAPIKey:      apiKey,
		TMDBAPIKey:          tmdbKey,
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          "127.0.0.1:0",
		ServiceAPIToken:     svcToken,
		AutoDownloadMode:    "off",
		Concurrency:         1,
		MaxHeight:           1080,
		DownloadDelay:       0,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeBest,
		SeasonTrailers:      true,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        15 * time.Second,
		TZ:                  "UTC",
		Version:             "v0.3.0-test",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jfClient := jellyfin.NewClient(jellyfin.Options{
		BaseURL:        cfg.JellyfinURL,
		APIKey:         cfg.JellyfinAPIKey,
		Redactor:       cfg.NewRedactor(),
		IncludeSeasons: cfg.SeasonTrailers,
	})

	runner := &testutil.FakeMediaRunner{
		ProbePayload: map[string]string{
			"https://www.youtube.com/watch?v=8g18jFHCLXk": `{"id":"8g18jFHCLXk","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":184,"language":"en","height":1080}`,
			"https://www.youtube.com/watch?v=xEQP4VVuyrY": `{"id":"xEQP4VVuyrY","title":"Severance Official Trailer","channel":"Apple TV","duration":145,"language":"en","height":1080}`,
			"https://www.youtube.com/watch?v=S1TR0000001": `{"id":"S1TR0000001","title":"Severance — Season 1 Official Trailer","channel":"Apple TV","duration":145,"language":"en","height":1080}`,
			"https://www.youtube.com/watch?v=S2TR0000002": `{"id":"S2TR0000002","title":"Severance — Season 2 Official Trailer","channel":"Apple TV","duration":155,"language":"en","height":1080}`,
		},
	}

	red := cfg.NewRedactor()
	tmdb := candidates.NewTMDBClient(tmdbKey, tmdbSrv.URL+"/3", nil, red)
	disc := candidates.NewDiscovererWithOptions(candidates.DiscovererOptions{
		Prober:         candidates.NewProber(runner, "yt-dlp", "", red),
		TMDB:           tmdb,
		SeriesLanguage: jfClient,
	})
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

	// 1. Trigger backfill scan queuing Movie, Series, Season 1, and Season 2 (skipping Virtual and Specials).
	scanReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/scan", bytes.NewBufferString(`{"mode":"all"}`))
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
	if scanSum.TotalItems != 4 || scanSum.QueuedCount != 4 {
		t.Fatalf("expected 4 eligible items queued (movie + series + 2 seasons), got %+v", scanSum)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		counts, _ := db.GetJobCounts(ctx)
		if counts[database.JobStateCompleted] == 4 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	counts, _ := db.GetJobCounts(ctx)
	if counts[database.JobStateCompleted] != 4 {
		t.Fatalf("expected 4 completed jobs, got %+v", counts)
	}

	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	resolvedSeriesDir, _ := filepath.EvalSymlinks(seriesDir)
	resolvedS1Dir, _ := filepath.EvalSymlinks(s1Dir)
	resolvedS2Dir, _ := filepath.EvalSymlinks(s2Dir)
	for _, wantFile := range []string{
		filepath.Join(resolvedMovieDir, "trailers", "Official Trailer.mp4"),
		filepath.Join(resolvedSeriesDir, "trailers", "Official Trailer.mp4"),
		filepath.Join(resolvedS1Dir, "trailers", "Official Trailer.mp4"),
		filepath.Join(resolvedS2Dir, "trailers", "Official Trailer.mp4"),
	} {
		if _, statErr := os.Stat(wantFile); statErr != nil {
			t.Fatalf("expected placed trailer %q: %v", wantFile, statErr)
		}
	}

	refreshed := mockJF.RefreshedIDs()
	if len(refreshed) != 4 {
		t.Fatalf("expected 4 Jellyfin refresh calls (movie, series, season-1, season-2), got %v", refreshed)
	}

	// 2. Second scan must be idempotent (0 missing, 0 queued).
	secondSum, err := sc.RunScan(ctx, scanner.ScanOptions{QueueMissing: true, Source: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	if secondSum.AlreadyPresentCount != 4 || secondSum.MissingCount != 0 || secondSum.QueuedCount != 0 {
		t.Fatalf("second scan was not idempotent: %+v", secondSum)
	}

	// 3. Verify HTTP API queries and status output.
	getJSON := func(path string) map[string]any {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+svcToken)
		r, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		defer r.Body.Close()
		var out map[string]any
		if decErr := json.NewDecoder(r.Body).Decode(&out); decErr != nil {
			t.Fatal(decErr)
		}
		return out
	}

	seasonsResp := getJSON("/api/v1/items?type=Season")
	if int(seasonsResp["count"].(float64)) != 2 {
		t.Fatalf("expected 2 Season items, got %+v", seasonsResp)
	}
	queryResp := getJSON("/api/v1/items?q=Severance")
	if int(queryResp["count"].(float64)) != 3 {
		t.Fatalf("expected 3 Severance items (Series + 2 Seasons), got %+v", queryResp)
	}
	statusResp := getJSON("/api/v1/status")
	invMap := statusResp["inventory"].(map[string]any)
	cfgMap := statusResp["config"].(map[string]any)
	if int(invMap["seasons"].(float64)) != 2 || cfgMap["season_trailers"] != true {
		t.Fatalf("unexpected status inventory/config: inv=%+v cfg=%+v", invMap, cfgMap)
	}
	candResp := getJSON("/api/v1/items/season-1/candidates")
	if candResp["item_name"] != "Severance - Season 1" || candResp["series_name"] != "Severance" || int(candResp["season_number"].(float64)) != 1 {
		t.Fatalf("unexpected season candidates metadata: %+v", candResp)
	}

	// 4. Verify manual re-download with force=true for season-2 returns 202 with qualified display name.
	dlReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/items/season-2/download", bytes.NewBufferString(`{"force":true}`))
	dlReq.Header.Set("Authorization", "Bearer "+svcToken)
	dlResp, err := http.DefaultClient.Do(dlReq)
	if err != nil {
		t.Fatal(err)
	}
	var dlParsed struct {
		Job database.JobRecord `json:"job"`
	}
	if decErr := json.NewDecoder(dlResp.Body).Decode(&dlParsed); decErr != nil {
		t.Fatal(decErr)
	}
	_ = dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusAccepted || dlParsed.Job.ItemType != "Season" || dlParsed.Job.ItemName != "Severance - Season 2" {
		t.Fatalf("unexpected manual force download on season-2: code=%d job=%+v", dlResp.StatusCode, dlParsed.Job)
	}
}

func TestMultiTrailerAllModeIntegration(t *testing.T) {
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
	// Pre-existing manual trailer that must be preserved.
	manualTrailer := filepath.Join(movieDir, "Dune (2021)-trailer.mp4")
	if err := os.WriteFile(manualTrailer, []byte("manual-trailer"), 0o644); err != nil {
		t.Fatal(err)
	}

	const apiKey = "multi-jf-key"
	const svcToken = "multi-svc-token"

	mockJF := testutil.NewMockJellyfin(apiKey, []jellyfin.MediaItem{
		{
			Id:             "movie-1",
			Name:           "Dune",
			Type:           "Movie",
			ProductionYear: 2021,
			Path:           filepath.Join(movieDir, "Dune (2021).mkv"),
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"},
				{Name: "Official Trailer Mirror", Url: "https://youtu.be/8g18jFHCLXk?si=dup"},
				{Name: "Broken Trailer", Url: "https://www.youtube.com/watch?v=BROKEN00001"},
				{Name: "Main Trailer", Url: "https://vimeo.com/1084537"},
			},
		},
		{
			Id:             "series-1",
			Name:           "Severance",
			Type:           "Series",
			ProductionYear: 2022,
			Path:           seriesDir,
			RemoteTrailers: []jellyfin.RemoteTrailer{
				{Name: "Series Trailer", Url: "https://www.youtube.com/watch?v=xEQP4VVuyrY"},
				{Name: "Featurette Clip", Url: "https://www.youtube.com/watch?v=SECOND00002"},
			},
		},
	})
	defer mockJF.Close()

	cfg := config.Config{
		JellyfinURL:         mockJF.Server.URL,
		JellyfinAPIKey:      apiKey,
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          "127.0.0.1:0",
		ServiceAPIToken:     svcToken,
		AutoDownloadMode:    "off",
		Concurrency:         1,
		MaxHeight:           1080,
		DownloadDelay:       0,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeAll,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        15 * time.Second,
		TZ:                  "UTC",
		Version:             "v0.6.0-test",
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
		FailDownload: map[string]string{
			"https://www.youtube.com/watch?v=BROKEN00001": "ERROR: Video unavailable",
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
		PollEvery:  15 * time.Millisecond,
		RetryPolicy: &jobs.RetryPolicy{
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

	// 1. Trigger scan --all: queues 3 distinct movie URLs (mirror deduplicated) + 2 series URLs = 5 jobs.
	scanReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/scan", bytes.NewBufferString(`{"mode":"all"}`))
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
	if scanSum.QueuedCount != 5 || scanSum.MissingTrailersCount != 5 || scanSum.TrailerDownloadMode != "all" {
		t.Fatalf("expected 5 queued distinct trailers in all mode, got %+v", scanSum)
	}

	// 2. Wait for 4 completed + 1 failed (Broken Trailer does not block remaining trailers).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		counts, _ := db.GetJobCounts(ctx)
		if counts[database.JobStateCompleted] == 4 && counts[database.JobStateFailed] == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	counts, _ := db.GetJobCounts(ctx)
	if counts[database.JobStateCompleted] != 4 || counts[database.JobStateFailed] != 1 {
		t.Fatalf("expected 4 completed + 1 failed jobs, got %+v", counts)
	}

	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	resolvedSeriesDir, _ := filepath.EvalSymlinks(seriesDir)
	for _, wantFile := range []string{
		manualTrailer,
		filepath.Join(resolvedMovieDir, "trailers", "Official Trailer [youtube-8g18jFHCLXk].mp4"),
		filepath.Join(resolvedMovieDir, "trailers", "Main Trailer [vimeo-1084537].mp4"),
		filepath.Join(resolvedSeriesDir, "trailers", "Series Trailer [youtube-xEQP4VVuyrY].mp4"),
		filepath.Join(resolvedSeriesDir, "trailers", "Featurette Clip [youtube-SECOND00002].mp4"),
	} {
		if _, statErr := os.Stat(wantFile); statErr != nil {
			t.Fatalf("expected trailer file %q: %v", wantFile, statErr)
		}
	}

	// Check GET /api/v1/items/movie-1 reports 2 downloaded trailers and 3 local files.
	itemReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/items/movie-1", nil)
	itemReq.Header.Set("Authorization", "Bearer "+svcToken)
	itemResp, err := http.DefaultClient.Do(itemReq)
	if err != nil {
		t.Fatal(err)
	}
	var itemDetail struct {
		Item               database.ItemRecord                `json:"item"`
		DownloadedTrailers []database.DownloadedTrailerRecord `json:"downloaded_trailers"`
	}
	if err := json.NewDecoder(itemResp.Body).Decode(&itemDetail); err != nil {
		t.Fatal(err)
	}
	_ = itemResp.Body.Close()
	if len(itemDetail.DownloadedTrailers) != 2 || len(itemDetail.Item.LocalTrailers) != 3 {
		t.Fatalf("unexpected movie-1 detail after download: %+v", itemDetail)
	}

	if refreshed := mockJF.RefreshedIDs(); len(refreshed) != 4 {
		t.Fatalf("expected 4 Jellyfin refresh calls (one per placed trailer), got %v", refreshed)
	}

	// 3. Delete one downloaded trailer from disk, rescan: only the deleted trailer (plus the still-missing broken one) queues.
	deletedPath := filepath.Join(resolvedSeriesDir, "trailers", "Featurette Clip [youtube-SECOND00002].mp4")
	if err := os.Remove(deletedPath); err != nil {
		t.Fatal(err)
	}
	rescanSum, err := sc.RunScan(ctx, scanner.ScanOptions{QueueMissing: true, Source: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	if rescanSum.MissingCount != 2 || rescanSum.QueuedCount != 2 {
		t.Fatalf("expected deleted series trailer + broken movie trailer queued on rescan, got %+v", rescanSum)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		counts, _ = db.GetJobCounts(ctx)
		if counts[database.JobStateCompleted] == 5 && counts[database.JobStateFailed] == 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if counts[database.JobStateCompleted] != 5 || counts[database.JobStateFailed] != 2 {
		t.Fatalf("expected 5 completed and 2 failed jobs after rescan, got %+v", counts)
	}
	if _, statErr := os.Stat(deletedPath); statErr != nil {
		t.Fatalf("expected deleted trailer %q restored after rescan: %v", deletedPath, statErr)
	}
}

func TestMigrateWorkflowEndToEndIntegration(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	for _, d := range []string{movieDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	movieFile := filepath.Join(movieDir, "Dune (2021).mkv")
	inlineTrailer := filepath.Join(movieDir, "Dune (2021)-trailer.mkv")
	inlineSub := filepath.Join(movieDir, "Dune (2021)-trailer.en.srt")
	for _, f := range []string{movieFile, inlineTrailer, inlineSub} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	const apiKey = "integration-jf-key"
	const svcToken = "integration-svc-token"
	mockJF := testutil.NewMockJellyfin(apiKey, []jellyfin.MediaItem{
		{
			Id:             "movie-1",
			Name:           "Dune",
			Type:           "Movie",
			ProductionYear: 2021,
			Path:           movieFile,
		},
	})
	defer mockJF.Close()

	cfg := config.Config{
		JellyfinURL:         mockJF.Server.URL,
		JellyfinAPIKey:      apiKey,
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          "127.0.0.1:0",
		ServiceAPIToken:     svcToken,
		AutoDownloadMode:    "off",
		Concurrency:         1,
		MaxHeight:           1080,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeBest,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        15 * time.Second,
		TZ:                  "UTC",
		Version:             "v0.7.0-test",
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
	red := cfg.NewRedactor()
	runner := &testutil.FakeMediaRunner{}
	disc := candidates.NewDiscoverer(candidates.NewProber(runner, "yt-dlp", "", red), nil)
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := jobs.NewManager(jobs.ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jfClient,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
	})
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

	// 1. Dry-run leaves files untouched.
	dryReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":true}`))
	dryReq.Header.Set("Authorization", "Bearer "+svcToken)
	dryResp, err := http.DefaultClient.Do(dryReq)
	if err != nil {
		t.Fatal(err)
	}
	var drySum scanner.MigrateSummary
	if err := json.NewDecoder(dryResp.Body).Decode(&drySum); err != nil {
		t.Fatal(err)
	}
	_ = dryResp.Body.Close()
	if !drySum.DryRun || drySum.PlannedCount != 1 || drySum.MovedCount != 0 || drySum.SidecarsPlannedCount != 1 {
		t.Fatalf("unexpected dry-run summary: %+v", drySum)
	}
	if _, statErr := os.Stat(inlineTrailer); statErr != nil {
		t.Fatalf("dry-run should preserve inline trailer: %v", statErr)
	}

	// 2. Apply moves trailer + sidecar into trailers/ and triggers Jellyfin refresh.
	applyReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":false}`))
	applyReq.Header.Set("Authorization", "Bearer "+svcToken)
	applyResp, err := http.DefaultClient.Do(applyReq)
	if err != nil {
		t.Fatal(err)
	}
	var applySum scanner.MigrateSummary
	if err := json.NewDecoder(applyResp.Body).Decode(&applySum); err != nil {
		t.Fatal(err)
	}
	_ = applyResp.Body.Close()
	if applySum.DryRun || applySum.MovedCount != 1 || applySum.SidecarsMovedCount != 1 || applySum.RefreshedCount != 1 {
		t.Fatalf("unexpected apply summary: %+v", applySum)
	}

	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	movedTrailer := filepath.Join(resolvedMovieDir, "trailers", "Dune (2021)-trailer.mkv")
	movedSub := filepath.Join(resolvedMovieDir, "trailers", "Dune (2021)-trailer.en.srt")
	for _, f := range []string{movedTrailer, movedSub} {
		if _, statErr := os.Stat(f); statErr != nil {
			t.Fatalf("expected migrated file %q: %v", f, statErr)
		}
	}
	if len(mockJF.RefreshedIDs()) != 1 || mockJF.RefreshedIDs()[0] != "movie-1" {
		t.Fatalf("expected Jellyfin refresh for movie-1, got %v", mockJF.RefreshedIDs())
	}

	// 3. Subsequent inventory scan recognizes the moved trailer inside trailers/.
	scanReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/scan", bytes.NewBufferString(`{"mode":"inventory"}`))
	scanReq.Header.Set("Authorization", "Bearer "+svcToken)
	scanResp, err := http.DefaultClient.Do(scanReq)
	if err != nil {
		t.Fatal(err)
	}
	var scanSum scanner.ScanSummary
	if err := json.NewDecoder(scanResp.Body).Decode(&scanSum); err != nil {
		t.Fatal(err)
	}
	_ = scanResp.Body.Close()
	if scanSum.AlreadyPresentCount != 1 || scanSum.MissingCount != 0 {
		t.Fatalf("expected moved trailer recognized on follow-up scan, got %+v", scanSum)
	}
	item, err := db.GetItem(ctx, "movie-1")
	if err != nil {
		t.Fatal(err)
	}
	if !item.HasLocalTrailer || !strings.Contains(strings.Join(item.LocalTrailers, ","), movedTrailer) {
		t.Fatalf("expected item local_trailers to contain %q, got %+v", movedTrailer, item.LocalTrailers)
	}
}

func TestPlexWorkflowIntegration(t *testing.T) {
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
	movieFile := filepath.Join(movieDir, "Dune (2021).mkv")
	if err := os.WriteFile(movieFile, []byte("movie"), 0o644); err != nil {
		t.Fatal(err)
	}

	const plexToken = "integration-plex-token"
	const svcToken = "integration-svc-token"
	const tmdbKey = "integration-tmdb-key"

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/movie/438631/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"name": "Official Trailer", "key": "8g18jFHCLXk", "site": "YouTube", "type": "Trailer", "official": true, "iso_639_1": "en", "size": 1080},
				},
			})
		case "/3/tv/95396/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"name": "Official Trailer", "key": "xEQP4VVuyrY", "site": "YouTube", "type": "Trailer", "official": true, "iso_639_1": "en", "size": 1080},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tmdbSrv.Close()

	mockPlex := testutil.NewMockPlex(plexToken, []testutil.MockPlexItem{
		{
			RatingKey: "10",
			Title:     "Dune",
			Type:      "movie",
			Year:      2021,
			AddedAt:   1700000200,
			Path:      movieFile,
			TMDBID:    "438631",
		},
		{
			RatingKey: "20",
			Title:     "Severance",
			Type:      "show",
			Year:      2022,
			AddedAt:   1700000100,
			Path:      seriesDir,
			TMDBID:    "95396",
		},
	})
	defer mockPlex.Close()

	env := map[string]string{
		"PLEX_URL":              mockPlex.Server.URL,
		"PLEX_TOKEN":            plexToken,
		"MEDIA_PATH":            mediaRoot,
		"CONFIG_PATH":           configDir,
		"LISTEN_ADDR":           "127.0.0.1:0",
		"SERVICE_API_TOKEN":     svcToken,
		"TMDB_API_KEY":          tmdbKey,
		"AUTO_DOWNLOAD_MODE":    "off",
		"DOWNLOAD_DELAY":        "0s",
		"TRAILER_DOWNLOAD_MODE": config.TrailerDownloadModeBest,
		"COMMAND_TIMEOUT":       "1m",
		"PROBE_TIMEOUT":         "15s",
	}
	cfg, err := config.LoadFromEnv(func(k string) string { return env[k] }, "v0.9.0-test")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TrailerDirName != "Trailers" || filepath.Base(cfg.DBPath()) != "trailers-plex.db" {
		t.Fatalf("unexpected Plex defaults: dir=%q db=%q", cfg.TrailerDirName, cfg.DBPath())
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	red := cfg.NewRedactor()
	plexClient := plex.NewClient(plex.Options{
		BaseURL:  cfg.PlexURL,
		Token:    cfg.PlexToken,
		Redactor: red,
	})
	runner := &testutil.FakeMediaRunner{
		ProbePayload: map[string]string{
			"https://www.youtube.com/watch?v=8g18jFHCLXk": `{"id":"8g18jFHCLXk","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":184,"language":"en","height":1080}`,
			"https://www.youtube.com/watch?v=xEQP4VVuyrY": `{"id":"xEQP4VVuyrY","title":"Severance Official Trailer","channel":"Apple TV","duration":145,"language":"en","height":1080}`,
		},
	}
	tmdb := candidates.NewTMDBClient(tmdbKey, tmdbSrv.URL+"/3", nil, red)
	disc := candidates.NewDiscovererWithOptions(candidates.DiscovererOptions{
		Prober:         candidates.NewProber(runner, "yt-dlp", "", red),
		TMDB:           tmdb,
		SeriesLanguage: plexClient,
	})
	dl := downloader.NewDownloader(runner, "yt-dlp", "ffprobe", red)
	mgr := jobs.NewManager(jobs.ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   plexClient,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  20 * time.Millisecond,
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	sc := scanner.New(cfg, db, plexClient, mgr, red, nil)
	apiSrv := httpapi.NewServer(httpapi.ServerOptions{
		Config:           cfg,
		DB:               db,
		Jellyfin:         plexClient,
		Discoverer:       disc,
		Jobs:             mgr,
		Scanner:          sc,
		Redactor:         red,
		SkipBinaryChecks: true,
	})
	defer func() { _ = apiSrv.Shutdown(context.Background()) }()

	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	// 1. Trigger backfill scan queuing both Movie and Show via TMDb discovery.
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
		t.Fatalf("expected 2 queued Plex items, got %+v", scanSum)
	}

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
		t.Fatalf("expected 2 completed Plex jobs, got %+v", counts)
	}

	// Verify exact "Trailers" directory casing via os.ReadDir (case-safe even on macOS).
	for _, itemDir := range []string{movieDir, seriesDir} {
		entries, readErr := os.ReadDir(itemDir)
		if readErr != nil {
			t.Fatal(readErr)
		}
		foundExact := false
		for _, e := range entries {
			if e.IsDir() && e.Name() == "Trailers" {
				foundExact = true
			}
		}
		if !foundExact {
			t.Fatalf("expected exact Trailers directory in %q, entries=%v", itemDir, entries)
		}
		if _, statErr := os.Stat(filepath.Join(itemDir, "Trailers", "Official Trailer.mp4")); statErr != nil {
			t.Fatalf("expected placed trailer in %q: %v", itemDir, statErr)
		}
	}

	if refreshed := mockPlex.RefreshedIDs(); len(refreshed) != 2 {
		t.Fatalf("expected 2 Plex refresh calls, got %v", refreshed)
	}

	// 2. Second scan must be idempotent.
	secondSum, err := sc.RunScan(ctx, scanner.ScanOptions{QueueMissing: true, Source: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	if secondSum.AlreadyPresentCount != 2 || secondSum.MissingCount != 0 || secondSum.QueuedCount != 0 {
		t.Fatalf("second Plex scan was not idempotent: %+v", secondSum)
	}

	// 3. Status exposes plex reachable and redacts PLEX_TOKEN.
	stReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/status", nil)
	stReq.Header.Set("Authorization", "Bearer "+svcToken)
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil {
		t.Fatal(err)
	}
	var stBuf bytes.Buffer
	_, _ = stBuf.ReadFrom(stResp.Body)
	_ = stResp.Body.Close()
	if !strings.Contains(stBuf.String(), `"plex":{"reachable":true`) || strings.Contains(stBuf.String(), plexToken) {
		t.Fatalf("unexpected Plex status JSON: %s", stBuf.String())
	}

	// 4. Multipart Plex webhook returns 202 accepted.
	var mwBuf bytes.Buffer
	mw := multipart.NewWriter(&mwBuf)
	if err := mw.WriteField("payload", `{"event":"library.new","Metadata":{"type":"movie","ratingKey":"10"}}`); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	whReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/webhooks/plex", &mwBuf)
	whReq.Header.Set("Content-Type", mw.FormDataContentType())
	whReq.Header.Set("Authorization", "Bearer "+svcToken)
	whResp, err := http.DefaultClient.Do(whReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = whResp.Body.Close()
	if whResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected Plex webhook 202, got %d", whResp.StatusCode)
	}
	time.Sleep(50 * time.Millisecond)
}
