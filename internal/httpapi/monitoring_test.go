package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
	"github.com/sajadabedi/reeleel/internal/scanner"
)

type countingStubJF struct {
	stubAPIJF
	sysInfoCalls atomic.Int32
	failSysInfo  atomic.Bool
}

func (c *countingStubJF) GetSystemInfo(ctx context.Context) (*jellyfin.SystemInfo, error) {
	c.sysInfoCalls.Add(1)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if c.failSysInfo.Load() {
		return nil, errors.New("media server unreachable")
	}
	return c.stubAPIJF.GetSystemInfo(ctx)
}

func TestReadOnlyStatusTokenAndPrometheusMetrics(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}

	const adminToken = "admin-service-secret"
	const statusToken = "readonly-dashboard-secret"
	const pingURL = "https://hc-ping.com/very-secret-uuid"

	cfg := config.Config{
		JellyfinURL:             "http://localhost:8096",
		JellyfinAPIKey:          "jf-secret",
		MediaPath:               mediaRoot,
		ConfigPath:              configDir,
		ListenAddr:              "127.0.0.1:0",
		ServiceAPIToken:         adminToken,
		StatusAPIToken:          statusToken,
		HealthcheckPingURL:      pingURL,
		HealthcheckPingInterval: 5 * time.Minute,
		AutoDownloadMode:        "new",
		TrailerDownloadMode:     config.TrailerDownloadModeAll,
		Concurrency:             1,
		MaxHeight:               1080,
		TrailerDirName:          "trailers",
		TrailerFilename:         "Official Trailer.mp4",
		CommandTimeout:          time.Minute,
		ProbeTimeout:            10 * time.Second,
		TZ:                      "UTC",
		Version:                 "v0.9.2",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Seed inventory, downloaded trailers, and jobs.
	if err := db.UpsertItem(ctx, database.ItemRecord{
		JellyfinID:      "m1",
		Name:            "Dune",
		Type:            "Movie",
		HasLocalTrailer: true,
		LocalTrailers:   []string{"/data/Dune/trailers/Official Trailer [youtube-abc12345678].mp4"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertItem(ctx, database.ItemRecord{
		JellyfinID:      "s1",
		Name:            "Severance",
		Type:            "Series",
		HasLocalTrailer: false,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertDownloadedTrailer(ctx, database.DownloadedTrailerRecord{
		JellyfinItemID: "m1",
		TrailerKey:     "youtube:abc12345678",
		CandidateURL:   "https://www.youtube.com/watch?v=abc12345678",
		FinalMediaPath: "/data/Dune/trailers/Official Trailer [youtube-abc12345678].mp4",
		SizeBytes:      12345678,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateJob(ctx, database.JobRecord{
		ID:             "job-queued",
		JellyfinItemID: "s1",
		ItemName:       "Severance",
		ItemType:       "Series",
		State:          database.JobStateQueued,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateJob(ctx, database.JobRecord{
		ID:             "job-failed",
		JellyfinItemID: "m1",
		ItemName:       "Dune",
		ItemType:       "Movie",
		State:          database.JobStateFailed,
	}); err != nil {
		t.Fatal(err)
	}

	jf := &countingStubJF{}
	red := cfg.NewRedactor()
	disc := candidates.NewDiscoverer(candidates.NewProber(fakeProbeCmd{}, "yt-dlp", "", red), nil)
	dl := downloader.NewDownloader(fakeProbeCmd{}, "yt-dlp", "ffprobe", red)
	mgr := jobs.NewManager(jobs.ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
	})
	sc := scanner.New(cfg, db, jf, mgr, red, nil)
	srv := NewServer(ServerOptions{
		Config:           cfg,
		DB:               db,
		Jellyfin:         jf,
		Discoverer:       disc,
		Jobs:             mgr,
		Scanner:          sc,
		Redactor:         red,
		SkipBinaryChecks: true,
	})
	defer func() { _ = srv.Shutdown(context.Background()) }()

	h := srv.Handler()

	// Unauthenticated /metrics must fail with 401.
	{
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET /metrics without auth expected 401, got %d", rec.Code)
		}
	}

	// Read-only STATUS_API_TOKEN must be rejected on non-status endpoints.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/items"},
		{http.MethodPost, "/api/v1/scan"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+statusToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with STATUS_API_TOKEN expected 401, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// STATUS_API_TOKEN succeeds on /api/v1/status and returns enriched inventory + active job count.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
		req.Header.Set("Authorization", "Bearer "+statusToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/status with STATUS_API_TOKEN expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, statusToken) || strings.Contains(body, adminToken) || strings.Contains(body, pingURL) {
			t.Fatalf("status response leaked secret: %s", body)
		}

		var payload struct {
			Inventory struct {
				Total              int   `json:"total"`
				WithTrailer        int   `json:"with_trailer"`
				Missing            int   `json:"missing"`
				DownloadedTrailers int   `json:"downloaded_trailers"`
				DownloadedBytes    int64 `json:"downloaded_bytes"`
			} `json:"inventory"`
			Jobs map[string]int `json:"jobs"`
			Config struct {
				StatusAPITokenSet      bool   `json:"status_api_token_set"`
				HealthcheckPingEnabled bool   `json:"healthcheck_ping_enabled"`
				AutoDownloadMode       string `json:"auto_download_mode"`
			} `json:"config"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("failed to decode status JSON: %v", err)
		}
		if payload.Inventory.Total != 2 || payload.Inventory.WithTrailer != 1 || payload.Inventory.Missing != 1 {
			t.Fatalf("unexpected inventory counts: %+v", payload.Inventory)
		}
		if payload.Inventory.DownloadedTrailers != 1 || payload.Inventory.DownloadedBytes != 12345678 {
			t.Fatalf("unexpected downloaded trailer stats: %+v", payload.Inventory)
		}
		if payload.Jobs["active"] != 1 || payload.Jobs["queued"] != 1 || payload.Jobs["failed"] != 1 {
			t.Fatalf("unexpected job counts: %+v", payload.Jobs)
		}
		if !payload.Config.StatusAPITokenSet || !payload.Config.HealthcheckPingEnabled || payload.Config.AutoDownloadMode != "new" {
			t.Fatalf("unexpected config summary: %+v", payload.Config)
		}
	}

	// STATUS_API_TOKEN succeeds on /metrics and reuses cached media server status.
	{
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer "+statusToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /metrics with STATUS_API_TOKEN expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("unexpected Content-Type: %q", ct)
		}
		metricsBody := rec.Body.String()
		for _, want := range []string{
			`reeleel_build_info{version="v0.9.2",server_type="jellyfin",auto_download_mode="new",trailer_download_mode="all"} 1`,
			`reeleel_media_server_up{server_type="jellyfin"} 1`,
			`reeleel_inventory_items_total 2`,
			`reeleel_inventory_items{type="movie"} 1`,
			`reeleel_inventory_items{type="series"} 1`,
			`reeleel_inventory_items_with_trailer 1`,
			`reeleel_inventory_items_missing_trailer 1`,
			`reeleel_downloaded_trailers_total 1`,
			`reeleel_downloaded_trailers_bytes 12345678`,
			`reeleel_jobs{state="queued"} 1`,
			`reeleel_jobs{state="failed"} 1`,
			`reeleel_jobs_active 1`,
			`reeleel_youtube_status{state="ok"} 1`,
		} {
			if !strings.Contains(metricsBody, want) {
				t.Errorf("metrics output missing %q\nfull output:\n%s", want, metricsBody)
			}
		}
	}

	// SERVICE_API_TOKEN also continues to work on /metrics.
	{
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /metrics with SERVICE_API_TOKEN expected 200, got %d", rec.Code)
		}
	}

	// Media server status should have been cached across all three rapid requests.
	if calls := jf.sysInfoCalls.Load(); calls != 1 {
		t.Fatalf("expected GetSystemInfo to be cached (1 call), got %d calls", calls)
	}

	// Cancelled client request must NOT poison the cached media-server-up state with false.
	{
		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil).WithContext(cancelCtx)
		req.Header.Set("Authorization", "Bearer "+statusToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer "+statusToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), `reeleel_media_server_up{server_type="jellyfin"} 1`) {
			t.Fatalf("cancelled request poisoned media_server_up cache:\n%s", rec.Body.String())
		}
	}

	// Genuine media server failure updates /metrics to 0 after /readyz observes it.
	jf.failSysInfo.Store(true)
	{
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /readyz when server down expected 503, got %d", rec.Code)
		}
	}
	{
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer "+statusToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), `reeleel_media_server_up{server_type="jellyfin"} 0`) {
			t.Fatalf("expected reeleel_media_server_up 0 when server down:\n%s", rec.Body.String())
		}
	}
}

func TestEscapePromLabel(t *testing.T) {
	got := escapePromLabel("v1.0\"beta\\test\nline2")
	want := `v1.0\"beta\\test\nline2`
	if got != want {
		t.Fatalf("escapePromLabel = %q, want %q", got, want)
	}
}

func TestFaviconEndpoints(t *testing.T) {
	srv := NewServer(ServerOptions{
		Config: config.Config{
			ServiceAPIToken: "admin-secret",
		},
	})
	h := srv.Handler()

	t.Run("favicon.svg", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/favicon.svg", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /favicon.svg expected 200, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "image/svg+xml" {
			t.Fatalf("GET /favicon.svg Content-Type = %q, want image/svg+xml", ct)
		}
		if !strings.Contains(rec.Body.String(), "<svg") {
			t.Fatalf("GET /favicon.svg did not return SVG content")
		}
	})

	t.Run("favicon.ico", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/favicon.ico", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /favicon.ico expected 200, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
			t.Fatalf("GET /favicon.ico Content-Type = %q, want image/png", ct)
		}
		body := rec.Body.Bytes()
		if len(body) < 8 || string(body[:8]) != "\x89PNG\r\n\x1a\n" {
			t.Fatalf("GET /favicon.ico did not return PNG content")
		}
	})
}
