package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

type stubAPIJF struct {
	items []jellyfin.MediaItem
}

func (s stubAPIJF) GetSystemInfo(_ context.Context) (*jellyfin.SystemInfo, error) {
	return &jellyfin.SystemInfo{ServerName: "MockFin", Version: "10.10.0"}, nil
}

func (s stubAPIJF) ListMediaItems(_ context.Context) ([]jellyfin.MediaItem, error) {
	return s.items, nil
}

func (s stubAPIJF) GetItem(_ context.Context, itemID string) (*jellyfin.MediaItem, error) {
	for _, it := range s.items {
		if it.Id == itemID {
			cp := it
			return &cp, nil
		}
	}
	return nil, jellyfin.ErrNotFound
}

func (s stubAPIJF) RefreshItem(_ context.Context, _ string) error {
	return nil
}

type fakeProbeCmd struct{}

func (fakeProbeCmd) Run(_ context.Context, _ string, _ ...string) ([]byte, []byte, error) {
	return []byte(`{"id":"8g18jFHCLXk","title":"Dune Official Trailer","channel":"Warner Bros. Pictures","duration":180,"language":"en","height":1080}`), nil, nil
}

func TestHTTPAPIAuthAndEndpoints(t *testing.T) {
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

	const apiToken = "service-bearer-secret"
	cfg := config.Config{
		JellyfinURL:     "http://localhost:8096",
		JellyfinAPIKey:  "jf-secret",
		MediaPath:       mediaRoot,
		ConfigPath:      configDir,
		ListenAddr:      "127.0.0.1:0",
		ServiceAPIToken: apiToken,
		Concurrency:     1,
		MaxHeight:       1080,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		CommandTimeout:  time.Minute,
		ProbeTimeout:    10 * time.Second,
		TZ:              "UTC",
		Version:         "v0.1.0",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := stubAPIJF{
		items: []jellyfin.MediaItem{
			{
				Id:             "dune-1",
				Name:           "Dune",
				Type:           "Movie",
				ProductionYear: 2021,
				Path:           filepath.Join(movieDir, "Dune (2021).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"}},
			},
		},
	}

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

	// Unauthenticated healthz and readyz must succeed.
	for _, p := range []string{"/healthz", "/readyz"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", p, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Request-Id") == "" {
			t.Fatalf("expected X-Request-Id header on %s", p)
		}
	}

	// /api/v1/status without token must fail with 401.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without token, got %d", rec.Code)
		}
	}

	// Authenticated /api/v1/status succeeds and redacts secrets.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, "jf-secret") || strings.Contains(body, apiToken) {
			t.Fatalf("status endpoint leaked secret: %s", body)
		}
		if !strings.Contains(body, `"trailer_languages":["en"]`) || !strings.Contains(body, `"trailer_language_strict":false`) || !strings.Contains(body, `"trailer_download_mode":"all"`) {
			t.Fatalf("status endpoint missing trailer config: %s", body)
		}
	}

	// POST /api/v1/scan inventories Dune.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/scan", bytes.NewBufferString(`{"dry_run":true}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("scan expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// GET /api/v1/items?missing=true returns Dune.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items?missing=true", nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("items expected 200, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "dune-1") {
			t.Fatalf("expected dune-1 in missing items: %s", rec.Body.String())
		}
	}

	// GET /api/v1/items/dune-1/candidates returns scored candidate.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items/dune-1/candidates", nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("candidates expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"selected":true`) {
			t.Fatalf("expected selected candidate: %s", rec.Body.String())
		}
	}

	// GET /api/v1/items/dune-1/candidates with language overrides and validation.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items/dune-1/candidates?languages=de,en&strict_language=true", nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("candidates override expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"resolved_languages":["de","en"]`) || !strings.Contains(rec.Body.String(), `"strict_language":true`) {
			t.Fatalf("expected resolved language override fields in response: %s", rec.Body.String())
		}

		for _, badPath := range []string{
			"/api/v1/items/dune-1/candidates?languages=de,,en",
			"/api/v1/items/dune-1/candidates?strict_language=notabool",
		} {
			badReq := httptest.NewRequest(http.MethodGet, badPath, nil)
			badReq.Header.Set("Authorization", "Bearer "+apiToken)
			badRec := httptest.NewRecorder()
			h.ServeHTTP(badRec, badReq)
			if badRec.Code != http.StatusBadRequest {
				t.Fatalf("%s expected 400, got %d: %s", badPath, badRec.Code, badRec.Body.String())
			}
		}
	}

	// POST /api/v1/items/dune-1/download validates languages and persists overrides, then DELETE cancels.
	{
		badReq := httptest.NewRequest(http.MethodPost, "/api/v1/items/dune-1/download", bytes.NewBufferString(`{"languages":["bad[lang]"]}`))
		badReq.Header.Set("Authorization", "Bearer "+apiToken)
		badRec := httptest.NewRecorder()
		h.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest || !strings.Contains(badRec.Body.String(), `"invalid_language"`) {
			t.Fatalf("expected 400 invalid_language, got %d: %s", badRec.Code, badRec.Body.String())
		}
	}

	var jobID string
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/items/dune-1/download", bytes.NewBufferString(`{"candidate_url":"https://www.youtube.com/watch?v=8g18jFHCLXk","max_height":1080,"languages":["de","en"],"strict_language":true}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("download expected 202, got %d: %s", rec.Code, rec.Body.String())
		}
		var parsed struct {
			Job database.JobRecord `json:"job"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(parsed.Job.Languages, []string{"de", "en"}) || !parsed.Job.StrictLanguage {
			t.Fatalf("expected language overrides persisted on job, got %+v", parsed.Job)
		}
		jobID = parsed.Job.ID
	}

	{
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/jobs/"+jobID, nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cancel expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"state":"cancelled"`) {
			t.Fatalf("expected cancelled state, got: %s", rec.Body.String())
		}
	}

	// OpenAPI spec endpoint works.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/openapi.yaml", nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "openapi: 3.1.0") {
			t.Fatalf("openapi expected 200 YAML, got %d", rec.Code)
		}
	}
}

func TestScanModesAndWebhookFiltering(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	for _, d := range []string{movieDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const apiToken = "service-bearer-secret"
	cfg := config.Config{
		JellyfinURL:      "http://localhost:8096",
		JellyfinAPIKey:   "jf-secret",
		MediaPath:        mediaRoot,
		ConfigPath:       configDir,
		ListenAddr:       "127.0.0.1:0",
		ServiceAPIToken:  apiToken,
		AutoDownloadMode: "new",
		Concurrency:      1,
		MaxHeight:        1080,
		TrailerDirName:   "trailers",
		TrailerFilename:  "Official Trailer.mp4",
		CommandTimeout:   time.Minute,
		ProbeTimeout:     10 * time.Second,
		TZ:               "UTC",
		Version:          "v0.1.0",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := stubAPIJF{
		items: []jellyfin.MediaItem{
			{
				Id:             "dune-1",
				Name:           "Dune",
				Type:           "Movie",
				ProductionYear: 2021,
				Path:           filepath.Join(movieDir, "Dune (2021).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"}},
			},
		},
	}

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

	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, body := range []string{`{"mode":"new","queue_missing":true}`, `{"mode":"invalid"}`} {
		rec := post("/api/v1/scan", body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_scan_mode"`) {
			t.Fatalf("body %s expected 400 invalid_scan_mode, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}

	rec := post("/api/v1/scan", `{"mode":"new"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mode=new expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var newSum scanner.ScanSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &newSum); err != nil {
		t.Fatal(err)
	}
	if !newSum.EstablishedBaseline || newSum.QueuedCount != 0 {
		t.Fatalf("expected baseline with 0 queued, got %+v", newSum)
	}

	rec = post("/api/v1/scan", `{"mode":"all"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mode=all expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var allSum scanner.ScanSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &allSum); err != nil {
		t.Fatal(err)
	}
	if allSum.QueuedCount != 1 {
		t.Fatalf("expected 1 queued in mode=all, got %+v", allSum)
	}

	whRec := post("/api/v1/webhooks/jellyfin", `{"NotificationType":"PlaybackStart","ItemId":"dune-1"}`)
	if whRec.Code != http.StatusAccepted {
		t.Fatalf("webhook expected 202, got %d: %s", whRec.Code, whRec.Body.String())
	}
	var whBody map[string]any
	if err := json.Unmarshal(whRec.Body.Bytes(), &whBody); err != nil {
		t.Fatal(err)
	}
	if whBody["accepted"] != false || whBody["ignored"] != true {
		t.Fatalf("expected ignored non-ItemAdded webhook, got %+v", whBody)
	}
}

func TestHTTPAPIMultiTrailerEndpoints(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	for _, d := range []string{movieDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const apiToken = "service-bearer-secret"
	cfg := config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "jf-secret",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          "127.0.0.1:0",
		ServiceAPIToken:     apiToken,
		Concurrency:         1,
		MaxHeight:           1080,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeAll,
		CommandTimeout:      time.Minute,
		ProbeTimeout:        10 * time.Second,
		TZ:                  "UTC",
		Version:             "v0.6.0-test",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := stubAPIJF{
		items: []jellyfin.MediaItem{
			{
				Id:             "dune-1",
				Name:           "Dune",
				Type:           "Movie",
				ProductionYear: 2021,
				Path:           filepath.Join(movieDir, "Dune (2021).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"},
					{Name: "Mirror", Url: "https://youtu.be/8g18jFHCLXk"},
					{Name: "Teaser", Url: "https://vimeo.com/1084537"},
				},
			},
		},
	}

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

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Validate invalid limit and trailer_download_mode errors on /scan, /candidates, and /download.
	if rec := doReq(http.MethodPost, "/api/v1/scan", `{"mode":"all","limit":-1}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_query"`) {
		t.Fatalf("expected 400 invalid_query on /scan with negative limit, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPost, "/api/v1/scan", `{"mode":"all","trailer_download_mode":"nope"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_trailer_mode"`) {
		t.Fatalf("expected 400 invalid_trailer_mode on /scan, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodGet, "/api/v1/items/dune-1/candidates?trailer_download_mode=nope", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on /candidates, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPost, "/api/v1/items/dune-1/download", `{"trailer_download_mode":"nope"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_trailer_mode"`) {
		t.Fatalf("expected 400 invalid_trailer_mode on /download, got %d: %s", rec.Code, rec.Body.String())
	}

	// GET /candidates with trailer_download_mode=all selects all distinct Jellyfin candidates.
	{
		rec := doReq(http.MethodGet, "/api/v1/items/dune-1/candidates?trailer_download_mode=all", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("candidates expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"resolved_languages":[`) {
			t.Fatalf("expected non-null resolved_languages array in candidates JSON, got %s", rec.Body.String())
		}
		var payload struct {
			TrailerDownloadMode string                 `json:"trailer_download_mode"`
			Candidates          []candidates.Candidate `json:"candidates"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.TrailerDownloadMode != "all" || len(payload.Candidates) != 2 {
			t.Fatalf("unexpected candidates payload: %+v", payload)
		}
		for _, c := range payload.Candidates {
			if !c.Selected {
				t.Fatalf("expected every Jellyfin candidate selected in all mode, got %+v", c)
			}
		}
	}

	// GET /candidates with empty resolved languages must emit [] rather than null.
	{
		rec := doReq(http.MethodGet, "/api/v1/items/dune-1/candidates?languages=original", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("candidates languages=original expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"resolved_languages":[]`) {
			t.Fatalf("expected resolved_languages:[] rather than null, got %s", rec.Body.String())
		}
	}

	// Pre-place one trailer on disk (via token filename) and verify POST /download queues only the missing one.
	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	if err := os.MkdirAll(filepath.Join(resolvedMovieDir, "trailers"), 0o755); err != nil {
		t.Fatal(err)
	}
	existingYT := filepath.Join(resolvedMovieDir, "trailers", "Official Trailer [youtube-8g18jFHCLXk].mp4")
	if err := os.WriteFile(existingYT, []byte("yt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertDownloadedTrailer(ctx, database.DownloadedTrailerRecord{
		JellyfinItemID: "dune-1",
		TrailerKey:     "youtube:8g18jFHCLXk",
		Provider:       "youtube",
		VideoID:        "8g18jFHCLXk",
		YouTubeVideoID: "8g18jFHCLXk",
		CandidateURL:   "https://www.youtube.com/watch?v=8g18jFHCLXk",
		FinalMediaPath: existingYT,
	}); err != nil {
		t.Fatal(err)
	}

	{
		rec := doReq(http.MethodPost, "/api/v1/items/dune-1/download", `{}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("download expected 202, got %d: %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Job                  database.JobRecord   `json:"job"`
			Jobs                 []database.JobRecord `json:"jobs"`
			Count                int                  `json:"count"`
			SkippedExistingCount int                  `json:"skipped_existing_count"`
			TrailerDownloadMode  string               `json:"trailer_download_mode"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Count != 1 || len(payload.Jobs) != 1 || payload.SkippedExistingCount != 1 || payload.TrailerDownloadMode != "all" {
			t.Fatalf("unexpected multi-trailer /download response: %+v", payload)
		}
		if payload.Job.TrailerKey != "vimeo:1084537" {
			t.Fatalf("expected missing vimeo job queued, got %+v", payload.Job)
		}
	}

	// Repeating /download while vimeo job is active returns 409 active_job_exists.
	if rec := doReq(http.MethodPost, "/api/v1/items/dune-1/download", `{}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"active_job_exists"`) {
		t.Fatalf("expected 409 active_job_exists, got %d: %s", rec.Code, rec.Body.String())
	}

	// GET /api/v1/items/dune-1 returns downloaded_trailers and active_jobs arrays.
	{
		rec := doReq(http.MethodGet, "/api/v1/items/dune-1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET item expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var detail struct {
			DownloadedTrailer  *database.DownloadedTrailerRecord  `json:"downloaded_trailer"`
			DownloadedTrailers []database.DownloadedTrailerRecord `json:"downloaded_trailers"`
			ActiveJob          *database.JobRecord                `json:"active_job"`
			ActiveJobs         []database.JobRecord               `json:"active_jobs"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.DownloadedTrailer == nil || len(detail.DownloadedTrailers) != 1 || detail.ActiveJob == nil || len(detail.ActiveJobs) != 1 {
			t.Fatalf("unexpected item detail arrays: %+v", detail)
		}
	}

	// Scan with trailer_download_mode=best skips item because a local trailer already exists.
	{
		rec := doReq(http.MethodPost, "/api/v1/scan", `{"mode":"all","trailer_download_mode":"best"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("scan best expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var sum scanner.ScanSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.TrailerDownloadMode != "best" || sum.AlreadyPresentCount != 1 || sum.QueuedCount != 0 {
			t.Fatalf("unexpected best-mode scan summary: %+v", sum)
		}
	}

	// Conflicting candidate_url and video_id must be rejected with 400 invalid_candidate_url.
	if rec := doReq(http.MethodPost, "/api/v1/items/dune-1/download", `{"candidate_url":"https://vimeo.com/1084537","video_id":"8g18jFHCLXk","force":true}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_candidate_url"`) {
		t.Fatalf("expected 400 invalid_candidate_url for conflicting inputs, got %d: %s", rec.Code, rec.Body.String())
	}

	// Matching candidate_url and video_id succeeds and inherits TrailerName from RemoteTrailers.
	{
		rec := doReq(http.MethodPost, "/api/v1/items/dune-1/download", `{"candidate_url":"https://www.youtube.com/watch?v=8g18jFHCLXk","video_id":"8g18jFHCLXk","force":true}`)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202 for matching candidate_url/video_id, got %d: %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Job database.JobRecord `json:"job"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Job.TrailerName != "Official Trailer" {
			t.Fatalf("expected inherited TrailerName %q, got %q", "Official Trailer", payload.Job.TrailerName)
		}
	}

	// GET /api/v1/items/dune-1 with multiple downloaded_trailers and active_jobs picks latest downloaded_trailer and first active_job.
	if err := db.UpsertDownloadedTrailer(ctx, database.DownloadedTrailerRecord{
		JellyfinItemID: "dune-1",
		TrailerKey:     "vimeo:1084537",
		Provider:       "vimeo",
		VideoID:        "1084537",
		CandidateURL:   "https://vimeo.com/1084537",
		TrailerName:    "Teaser",
		FinalMediaPath: filepath.Join(resolvedMovieDir, "trailers", "Teaser [vimeo-1084537].mp4"),
		DownloadedAt:   time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	{
		rec := doReq(http.MethodGet, "/api/v1/items/dune-1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET item expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var detail struct {
			DownloadedTrailer  *database.DownloadedTrailerRecord  `json:"downloaded_trailer"`
			DownloadedTrailers []database.DownloadedTrailerRecord `json:"downloaded_trailers"`
			ActiveJob          *database.JobRecord                `json:"active_job"`
			ActiveJobs         []database.JobRecord               `json:"active_jobs"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail.DownloadedTrailers) != 2 || detail.DownloadedTrailer == nil || detail.DownloadedTrailer.TrailerKey != "vimeo:1084537" {
			t.Fatalf("expected latest downloaded_trailer vimeo:1084537 among 2 rows, got %+v (list=%+v)", detail.DownloadedTrailer, detail.DownloadedTrailers)
		}
		if len(detail.ActiveJobs) != 2 || detail.ActiveJob == nil || detail.ActiveJob.ID != detail.ActiveJobs[0].ID {
			t.Fatalf("expected active_job to match active_jobs[0], got active=%+v list=%+v", detail.ActiveJob, detail.ActiveJobs)
		}
	}
}

type switchableAPIJF struct {
	serverName string
	version    string
	items      []jellyfin.MediaItem
	err        error
}

func (s *switchableAPIJF) GetSystemInfo(_ context.Context) (*jellyfin.SystemInfo, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &jellyfin.SystemInfo{ServerName: s.serverName, Version: s.version}, nil
}

func (s *switchableAPIJF) ListMediaItems(_ context.Context) ([]jellyfin.MediaItem, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.items, nil
}

func (s *switchableAPIJF) GetItem(_ context.Context, itemID string) (*jellyfin.MediaItem, error) {
	if s.err != nil {
		return nil, s.err
	}
	for _, it := range s.items {
		if it.Id == itemID {
			cp := it
			return &cp, nil
		}
	}
	return nil, jellyfin.ErrNotFound
}

func (s *switchableAPIJF) RefreshItem(_ context.Context, _ string) error {
	return s.err
}

func TestEmbyHTTPAPIStatusReadyzAndErrors(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	for _, d := range []string{mediaRoot, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const apiToken = "service-bearer-secret"
	const embyKey = "emby-secret-key"
	cfg := config.Config{
		EmbyURL:         "http://emby:8096",
		EmbyAPIKey:      embyKey,
		MediaPath:       mediaRoot,
		ConfigPath:      configDir,
		ListenAddr:      "127.0.0.1:0",
		ServiceAPIToken: apiToken,
		Concurrency:     1,
		MaxHeight:       1080,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		CommandTimeout:  time.Minute,
		ProbeTimeout:    10 * time.Second,
		TZ:              "UTC",
		Version:         "v0.4.0",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := &switchableAPIJF{serverName: "MockEmby", version: "4.10.3"}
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

	// Healthy /readyz reports checks.emby without checks.jellyfin.
	{
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /readyz expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Ready  bool              `json:"ready"`
			Checks map[string]string `json:"checks"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if !payload.Ready || payload.Checks["emby"] != "ok" {
			t.Fatalf("unexpected Emby /readyz payload: %+v", payload)
		}
		if _, hasJF := payload.Checks["jellyfin"]; hasJF {
			t.Fatalf("did not expect jellyfin check in Emby mode: %+v", payload.Checks)
		}
	}

	// Healthy /api/v1/status reports emby and omits jellyfin and secret values.
	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/status expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, embyKey) || strings.Contains(body, apiToken) {
			t.Fatalf("status endpoint leaked secret: %s", body)
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if _, hasJF := payload["jellyfin"]; hasJF {
			t.Fatalf("did not expect top-level jellyfin key in Emby status: %s", body)
		}
		embyMap, ok := payload["emby"].(map[string]any)
		if !ok || embyMap["reachable"] != true || embyMap["server_name"] != "MockEmby" {
			t.Fatalf("unexpected emby status block: %+v", payload["emby"])
		}
		cfgMap, ok := payload["config"].(map[string]any)
		if !ok || cfgMap["emby_url"] != "http://emby:8096" || cfgMap["emby_api_key_set"] != true {
			t.Fatalf("unexpected config summary: %+v", payload["config"])
		}
		if _, hasJFURL := cfgMap["jellyfin_url"]; hasJFURL {
			t.Fatalf("did not expect jellyfin_url in Emby config summary: %+v", cfgMap)
		}
		if _, hasJFKey := cfgMap["jellyfin_api_key_set"]; hasJFKey {
			t.Fatalf("did not expect jellyfin_api_key_set in Emby config summary: %+v", cfgMap)
		}
	}

	// Upstream Emby errors surface with "emby " prefix, redact secrets, and avoid "jellyfin".
	jf.err = &jellyfin.APIError{
		Server:     "emby",
		StatusCode: http.StatusUnauthorized,
		Method:     http.MethodGet,
		Path:       "/System/Info",
		Body:       "bad token=" + embyKey,
	}

	{
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET /readyz error expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, embyKey) || strings.Contains(strings.ToLower(body), "jellyfin") {
			t.Fatalf("readyz error leaked secret or mentioned jellyfin: %s", body)
		}
		var payload struct {
			Ready  bool              `json:"ready"`
			Checks map[string]string `json:"checks"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Ready || !strings.HasPrefix(payload.Checks["emby"], "error: emby ") {
			t.Fatalf("unexpected Emby error /readyz payload: %+v", payload)
		}
	}

	{
		req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/status error expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, embyKey) || strings.Contains(strings.ToLower(body), "jellyfin") {
			t.Fatalf("status error leaked secret or mentioned jellyfin: %s", body)
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		embyMap, ok := payload["emby"].(map[string]any)
		if !ok || embyMap["reachable"] != false {
			t.Fatalf("expected unreachable emby status, got %+v", payload["emby"])
		}
		errMsg, _ := embyMap["error"].(string)
		if !strings.HasPrefix(errMsg, "emby ") {
			t.Fatalf("expected emby error prefix, got %q", errMsg)
		}
	}

	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/scan", bytes.NewBufferString(`{"dry_run":true}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("POST /api/v1/scan error expected 502, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, embyKey) || strings.Contains(strings.ToLower(body), "jellyfin") {
			t.Fatalf("scan 502 leaked secret or mentioned jellyfin: %s", body)
		}
		var payload apiErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Error.Code != "scan_failed" || !strings.Contains(payload.Error.Message, "emby ") {
			t.Fatalf("unexpected scan 502 error payload: %+v", payload)
		}
	}
}

func TestHTTPAPIMigrateTrailers(t *testing.T) {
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
	inlineTrailer := filepath.Join(movieDir, "Dune (2021)-trailer.mp4")
	for _, f := range []string{movieFile, inlineTrailer} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	const apiToken = "migrate-token"
	cfg := config.Config{
		JellyfinURL:     "http://localhost:8096",
		JellyfinAPIKey:  "jf-secret",
		MediaPath:       mediaRoot,
		ConfigPath:      configDir,
		ListenAddr:      "127.0.0.1:0",
		ServiceAPIToken: apiToken,
		Concurrency:     1,
		MaxHeight:       1080,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		CommandTimeout:  time.Minute,
		ProbeTimeout:    10 * time.Second,
		TZ:              "UTC",
		Version:         "v0.7.0-test",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := stubAPIJF{
		items: []jellyfin.MediaItem{
			{
				Id:             "dune-1",
				Name:           "Dune",
				Type:           "Movie",
				ProductionYear: 2021,
				Path:           movieFile,
			},
		},
	}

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

	// 1. Requires auth.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":true}`))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without token, got %d", rec.Code)
		}
	}

	// 2. Rejects bad JSON, negative limit, and blank item_id.
	for _, tc := range []struct {
		body string
		code string
	}{
		{body: `{not-json`, code: "invalid_json"},
		{body: `{"limit":-1}`, code: "invalid_query"},
		{body: `{"item_ids":["  "]}`, code: "invalid_query"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(tc.body))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q: expected 400, got %d: %s", tc.body, rec.Code, rec.Body.String())
		}
		var env apiErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != tc.code {
			t.Fatalf("body %q: expected code %q, got %q", tc.body, tc.code, env.Error.Code)
		}
	}

	// 3. Unknown targeted item ID returns 404.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":true,"item_ids":["missing-id"]}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for unknown item_id, got %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 4. Dry-run plans without moving.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":true}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on dry-run, got %d: %s", rec.Code, rec.Body.String())
		}
		var sum scanner.MigrateSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
			t.Fatal(err)
		}
		if !sum.DryRun || sum.PlannedCount != 1 || sum.MovedCount != 0 {
			t.Fatalf("unexpected dry-run summary: %+v", sum)
		}
		if _, statErr := os.Stat(inlineTrailer); statErr != nil {
			t.Fatalf("expected inline trailer untouched in dry-run: %v", statErr)
		}
	}

	// 5. Apply moves trailer into trailers/.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":false}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on apply, got %d: %s", rec.Code, rec.Body.String())
		}
		var sum scanner.MigrateSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.DryRun || sum.MovedCount != 1 || sum.RefreshedCount != 1 {
			t.Fatalf("unexpected apply summary: %+v", sum)
		}
		resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
		if _, statErr := os.Stat(filepath.Join(resolvedMovieDir, "trailers", "Dune (2021)-trailer.mp4")); statErr != nil {
			t.Fatalf("expected trailer moved to trailers/: %v", statErr)
		}
	}

	// 6. Empty body defaults dry_run=false, and limit/item_ids filter accurately.
	alphaDir := filepath.Join(mediaRoot, "Movies", "Alpha (2020)")
	betaDir := filepath.Join(mediaRoot, "Movies", "Beta (2021)")
	for _, d := range []string{alphaDir, betaDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	alphaFile := filepath.Join(alphaDir, "Alpha (2020).mkv")
	alphaTrailer := filepath.Join(alphaDir, "Alpha (2020)-trailer.mp4")
	betaFile := filepath.Join(betaDir, "Beta (2021).mkv")
	betaTrailer := filepath.Join(betaDir, "Beta (2021)-trailer.mp4")
	for _, f := range []string{alphaFile, alphaTrailer, betaFile, betaTrailer} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	swJF := &switchableAPIJF{
		serverName: "MockFin",
		version:    "10.10.0",
		items: []jellyfin.MediaItem{
			{Id: "alpha-1", Name: "Alpha", Type: "Movie", ProductionYear: 2020, Path: alphaFile},
			{Id: "beta-1", Name: "Beta", Type: "Movie", ProductionYear: 2021, Path: betaFile},
		},
	}
	sc2 := scanner.New(cfg, db, swJF, mgr, red, nil)
	srv2 := NewServer(ServerOptions{
		Config:           cfg,
		DB:               db,
		Jellyfin:         swJF,
		Discoverer:       disc,
		Jobs:             mgr,
		Scanner:          sc2,
		Redactor:         red,
		SkipBinaryChecks: true,
	})
	defer func() { _ = srv2.Shutdown(context.Background()) }()
	h2 := srv2.Handler()

	// Dry-run with limit=1 over HTTP caps PlannedCount at 1.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":true,"limit":1}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for limit=1 dry-run, got %d: %s", rec.Code, rec.Body.String())
		}
		var sum scanner.MigrateSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
			t.Fatal(err)
		}
		if !sum.DryRun || sum.PlannedCount != 1 || sum.MovedCount != 0 {
			t.Fatalf("expected dry_run=true and PlannedCount=1, got %+v", sum)
		}
	}

	// Omitting dry_run + item_ids moves only beta-1 (defaults dry_run=false).
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{"item_ids":["beta-1"]}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for targeted empty dry_run, got %d: %s", rec.Code, rec.Body.String())
		}
		var sum scanner.MigrateSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.DryRun || sum.MovedCount != 1 {
			t.Fatalf("expected dry_run=false and 1 move for beta-1, got %+v", sum)
		}
		if _, err := os.Stat(alphaTrailer); err != nil {
			t.Fatalf("expected alpha trailer untouched when item_ids=[beta-1]: %v", err)
		}
	}

	// Empty request body {} defaults dry_run=false and moves remaining alpha-1.
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for {} body, got %d: %s", rec.Code, rec.Body.String())
		}
		var sum scanner.MigrateSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.DryRun || sum.MovedCount != 1 {
			t.Fatalf("expected {} body to apply remaining alpha-1 move, got %+v", sum)
		}
	}

	// Upstream Jellyfin ListMediaItems failure returns 502 migrate_failed with redacted secret.
	swJF.err = &jellyfin.APIError{
		Server:     "jellyfin",
		StatusCode: http.StatusUnauthorized,
		Method:     http.MethodGet,
		Path:       "/Items",
		Body:       "bad key jf-secret",
	}
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/trailers/migrate", bytes.NewBufferString(`{"dry_run":true}`))
		req.Header.Set("Authorization", "Bearer "+apiToken)
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 when upstream list fails, got %d: %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "jf-secret") {
			t.Fatalf("502 migrate_failed leaked secret: %s", rec.Body.String())
		}
		var env apiErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != "migrate_failed" {
			t.Fatalf("expected migrate_failed error code, got %q", env.Error.Code)
		}
	}
}

func TestReadyzDependenciesAndYouTubeStatusResume(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	mvDir := filepath.Join(mediaRoot, "Movies", "StatusMovie (2024)")
	for _, d := range []string{mvDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const apiToken = "status-secret-token"
	cfg := config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "jf-key",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          "127.0.0.1:0",
		ServiceAPIToken:     apiToken,
		Concurrency:         1,
		MaxHeight:           1080,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeAll,
		YTDLPJSRuntimes:     "quickjs",
		CommandTimeout:      time.Minute,
		ProbeTimeout:        10 * time.Second,
		TZ:                  "UTC",
		Version:             "v0.7.1",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	jf := stubAPIJF{
		items: []jellyfin.MediaItem{
			{Id: "mv-s", Name: "StatusMovie", Type: "Movie", Path: filepath.Join(mvDir, "StatusMovie (2024).mkv")},
		},
	}

	botErrRunner := func(_ context.Context, _ string, _ ...string) ([]byte, []byte, error) {
		return nil, []byte("ERROR: Sign in to confirm you’re not a bot"), os.ErrPermission
	}
	red := cfg.NewRedactor()
	disc := candidates.NewDiscoverer(candidates.NewProber(botErrRunnerAdapter(botErrRunner), "yt-dlp", "", red), nil)
	dl := downloader.NewDownloader(botErrRunnerAdapter(botErrRunner), "yt-dlp", "ffprobe", red)
	mgr := jobs.NewManager(jobs.ManagerOptions{
		Config:     cfg,
		DB:         db,
		Jellyfin:   jf,
		Discoverer: disc,
		Downloader: dl,
		Redactor:   red,
		PollEvery:  10 * time.Millisecond,
		RetryPolicy: &jobs.RetryPolicy{
			BotBlockCooldownFn: func(_ int) time.Duration { return 10 * time.Minute },
		},
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	job, err := mgr.Enqueue(ctx, jobs.EnqueueRequest{
		ItemID:       "mv-s",
		ItemName:     "StatusMovie",
		ItemType:     "Movie",
		CandidateURL: "https://www.youtube.com/watch?v=STATUS00001",
		DownloadMode: config.TrailerDownloadModeAll,
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().YouTubeBlocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !mgr.Status().YouTubeBlocked {
		t.Fatal("expected manager to become YouTubeBlocked")
	}

	// Prevent the always-failing fixture from immediately blocking the queue again on resume.
	if _, err := mgr.Cancel(ctx, job.ID); err != nil {
		t.Fatal(err)
	}

	sc := scanner.New(cfg, db, jf, mgr, red, nil)
	newTestHandler := func(deps downloader.DependencyReport) http.Handler {
		s := NewServer(ServerOptions{
			Config:       cfg,
			DB:           db,
			Jellyfin:     jf,
			Discoverer:   disc,
			Jobs:         mgr,
			Scanner:      sc,
			Redactor:     red,
			Dependencies: &deps,
		})
		t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
		return s.Handler()
	}

	// 1. Missing/unsupported JS runtime causes /readyz 503.
	badDeps := downloader.DependencyReport{
		YTDLP:     downloader.BinaryStatus{Found: true, Supported: true, Version: "2026.12.06"},
		FFProbe:   downloader.BinaryStatus{Found: true, Supported: true, Version: "9.1"},
		FFmpeg:    downloader.BinaryStatus{Found: true, Supported: true, Version: "9.1"},
		JSRuntime: downloader.JSRuntimeStatus{Configured: "quickjs", Runtime: "quickjs", Error: "quickjs (qjs) not found"},
	}
	badRec := httptest.NewRecorder()
	newTestHandler(badDeps).ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if badRec.Code != http.StatusServiceUnavailable || !strings.Contains(badRec.Body.String(), `"js_runtime":"error: quickjs (qjs) not found"`) {
		t.Fatalf("expected 503 with js_runtime error, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Supported quickjs-ng keeps /healthz and /readyz 200 OK even while YouTube is bot-blocked.
	goodDeps := downloader.DependencyReport{
		YTDLP:   downloader.BinaryStatus{Found: true, Supported: true, Version: "2026.12.06"},
		FFProbe: downloader.BinaryStatus{Found: true, Supported: true, Version: "9.1"},
		FFmpeg:  downloader.BinaryStatus{Found: true, Supported: true, Version: "9.1"},
		JSRuntime: downloader.JSRuntimeStatus{
			Configured: "quickjs",
			Runtime:    "quickjs-ng",
			Arg:        "quickjs",
			Version:    "0.18.0",
			Found:      true,
			Supported:  true,
		},
	}
	h := newTestHandler(goodDeps)

	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if healthRec.Code != http.StatusOK {
		t.Fatalf("expected /healthz 200, got %d", healthRec.Code)
	}
	readyRec := httptest.NewRecorder()
	h.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if readyRec.Code != http.StatusOK || !strings.Contains(readyRec.Body.String(), `"ready":true`) || !strings.Contains(readyRec.Body.String(), `"js_runtime":"ok (quickjs-ng 0.18.0)"`) {
		t.Fatalf("expected /readyz 200 while YT blocked, got %d: %s", readyRec.Code, readyRec.Body.String())
	}

	// 3. /api/v1/status reports youtube.status="blocked" + reason="bot_blocked" and dependencies.
	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	statusReq.Header.Set("Authorization", "Bearer "+apiToken)
	statusRec := httptest.NewRecorder()
	h.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var stPayload struct {
		YouTube      map[string]any              `json:"youtube"`
		Dependencies downloader.DependencyReport `json:"dependencies"`
	}
	if err := json.Unmarshal(statusRec.Body.Bytes(), &stPayload); err != nil {
		t.Fatal(err)
	}
	if stPayload.YouTube["status"] != "blocked" || stPayload.YouTube["blocked"] != true || stPayload.YouTube["reason"] != "bot_blocked" {
		t.Fatalf("unexpected youtube status payload: %+v", stPayload.YouTube)
	}
	if !stPayload.Dependencies.JSRuntime.Supported || stPayload.Dependencies.JSRuntime.Runtime != "quickjs-ng" {
		t.Fatalf("unexpected dependencies payload: %+v", stPayload.Dependencies)
	}

	// 4. POST /api/v1/youtube/resume requires auth and clears block to status="ok".
	unauthResume := httptest.NewRecorder()
	h.ServeHTTP(unauthResume, httptest.NewRequest(http.MethodPost, "/api/v1/youtube/resume", nil))
	if unauthResume.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token on /api/v1/youtube/resume, got %d", unauthResume.Code)
	}

	resumeReq := httptest.NewRequest(http.MethodPost, "/api/v1/youtube/resume", nil)
	resumeReq.Header.Set("Authorization", "Bearer "+apiToken)
	resumeRec := httptest.NewRecorder()
	h.ServeHTTP(resumeRec, resumeReq)
	if resumeRec.Code != http.StatusOK || !strings.Contains(resumeRec.Body.String(), `"resumed":true`) || !strings.Contains(resumeRec.Body.String(), `"status":"ok"`) {
		t.Fatalf("unexpected resume response: %d %s", resumeRec.Code, resumeRec.Body.String())
	}

	// 5. YTDLP_JS_RUNTIMES=none keeps /readyz 200 with js_runtime="disabled".
	disabledDeps := goodDeps
	disabledDeps.JSRuntime = downloader.JSRuntimeStatus{Configured: "none", Warning: "disabled"}
	disabledReady := httptest.NewRecorder()
	newTestHandler(disabledDeps).ServeHTTP(disabledReady, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if disabledReady.Code != http.StatusOK || !strings.Contains(disabledReady.Body.String(), `"js_runtime":"disabled"`) {
		t.Fatalf("expected /readyz 200 with js_runtime=disabled, got %d: %s", disabledReady.Code, disabledReady.Body.String())
	}
}

type botErrRunnerAdapter func(ctx context.Context, name string, args ...string) ([]byte, []byte, error)

func (f botErrRunnerAdapter) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	return f(ctx, name, args...)
}

type recordingScanJF struct {
	stubAPIJF
	gotItems chan string
}

func (r *recordingScanJF) GetSystemInfo(_ context.Context) (*jellyfin.SystemInfo, error) {
	return &jellyfin.SystemInfo{ServerName: "MockPlex", Version: "1.41.5"}, nil
}

func (r *recordingScanJF) GetItem(_ context.Context, itemID string) (*jellyfin.MediaItem, error) {
	if r.gotItems != nil {
		select {
		case r.gotItems <- itemID:
		default:
		}
	}
	return r.stubAPIJF.GetItem(context.Background(), itemID)
}

func newTestServerWithConfig(t *testing.T, cfg config.Config, jf interface {
	JellyfinProvider
	jobs.JellyfinClient
	scanner.JellyfinInventory
}) *Server {
	t.Helper()
	if cfg.MediaPath == "" || cfg.ConfigPath == "" {
		tmp := t.TempDir()
		cfg.MediaPath = filepath.Join(tmp, "data")
		cfg.ConfigPath = filepath.Join(tmp, "config")
		for _, d := range []string{cfg.MediaPath, cfg.ConfigPath} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.ServiceAPIToken = "svc-tok"
	cfg.Concurrency = 1
	cfg.MaxHeight = 1080
	if cfg.TrailerDirName == "" {
		cfg.TrailerDirName = "trailers"
	}
	cfg.TrailerFilename = "Official Trailer.mp4"
	cfg.CommandTimeout = time.Minute
	cfg.ProbeTimeout = 10 * time.Second
	cfg.TZ = "UTC"
	cfg.Version = "v0.9.0"

	db, err := database.Open(context.Background(), cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	red := cfg.NewRedactor()
	mgr := jobs.NewManager(jobs.ManagerOptions{Config: cfg, DB: db, Jellyfin: jf, Redactor: red})
	sc := scanner.New(cfg, db, jf, mgr, red, nil)
	srv := NewServer(ServerOptions{
		Config:           cfg,
		DB:               db,
		Jellyfin:         jf,
		Jobs:             mgr,
		Scanner:          sc,
		Redactor:         red,
		SkipBinaryChecks: true,
	})
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return srv
}

func TestHTTPAPIPlexStatusAndWebhook(t *testing.T) {
	newPlexServer := func(t *testing.T, seasonTrailers bool, webhookSecret string) (*Server, chan string) {
		t.Helper()
		tmp := t.TempDir()
		mediaRoot := filepath.Join(tmp, "data")
		configDir := filepath.Join(tmp, "config")
		for _, d := range []string{mediaRoot, configDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		gotCh := make(chan string, 10)
		jf := &recordingScanJF{
			stubAPIJF: stubAPIJF{
				items: []jellyfin.MediaItem{
					{Id: "m-1", Name: "Dune", Type: "Movie", Path: filepath.Join(mediaRoot, "Dune.mkv")},
					{Id: "sh-1", Name: "Dark", Type: "Series", Path: filepath.Join(mediaRoot, "Dark")},
					{Id: "se-1", Name: "Season 1", Type: "Season", SeriesId: "sh-1", Path: filepath.Join(mediaRoot, "Dark", "Season 01")},
				},
			},
			gotItems: gotCh,
		}
		srv := newTestServerWithConfig(t, config.Config{
			PlexURL:        "http://plex:32400",
			PlexToken:      "plex-secret-tok",
			MediaPath:      mediaRoot,
			ConfigPath:     configDir,
			WebhookSecret:  webhookSecret,
			TrailerDirName: "Trailers",
			SeasonTrailers: seasonTrailers,
		}, jf)
		return srv, gotCh
	}

	buildMultipart := func(t *testing.T, payloadJSON string, includeThumb bool) (*bytes.Buffer, string) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if payloadJSON != "" {
			if err := mw.WriteField("payload", payloadJSON); err != nil {
				t.Fatal(err)
			}
		}
		if includeThumb {
			part, err := mw.CreateFormFile("thumb", "cover.jpg")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(part, "fake-jpeg"); err != nil {
				t.Fatal(err)
			}
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		return &buf, mw.FormDataContentType()
	}

	srv, gotCh := newPlexServer(t, false, "wh-secret")
	h := srv.Handler()

	// /readyz reports "plex": "ok"
	readyRec := httptest.NewRecorder()
	h.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if readyRec.Code != http.StatusOK || !strings.Contains(readyRec.Body.String(), `"plex":"ok"`) {
		t.Fatalf("expected /readyz plex ok, got %d: %s", readyRec.Code, readyRec.Body.String())
	}

	// /api/v1/status reports "plex" block and redacts PLEX_TOKEN
	stReq := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	stReq.Header.Set("Authorization", "Bearer svc-tok")
	stRec := httptest.NewRecorder()
	h.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status expected 200, got %d: %s", stRec.Code, stRec.Body.String())
	}
	stBody := stRec.Body.String()
	if !strings.Contains(stBody, `"plex":{"reachable":true`) || strings.Contains(stBody, "plex-secret-tok") || !strings.Contains(stBody, `"plex_token_set":true`) {
		t.Fatalf("unexpected Plex status response: %s", stBody)
	}

	// Auth failure
	body, ct := buildMultipart(t, `{"event":"library.new","Metadata":{"type":"movie","ratingKey":"m-1"}}`, true)
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex", body)
	unauthReq.Header.Set("Content-Type", ct)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without webhook auth, got %d", unauthRec.Code)
	}

	// Multipart movie with ?secret= query auth and thumb file
	body, ct = buildMultipart(t, `{"event":"library.new","Metadata":{"type":"movie","ratingKey":"m-1"}}`, true)
	movieReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex?secret=wh-secret", body)
	movieReq.Header.Set("Content-Type", ct)
	movieRec := httptest.NewRecorder()
	h.ServeHTTP(movieRec, movieReq)
	if movieRec.Code != http.StatusAccepted || !strings.Contains(movieRec.Body.String(), `"accepted":true`) || !strings.Contains(movieRec.Body.String(), `"item_id":"m-1"`) {
		t.Fatalf("expected accepted movie webhook, got %d: %s", movieRec.Code, movieRec.Body.String())
	}

	// Episode with SeasonTrailers=false queues only show grandparentRatingKey
	body, ct = buildMultipart(t, `{"event":"library.new","Metadata":{"type":"episode","ratingKey":"ep-1","parentRatingKey":"se-1","grandparentRatingKey":"sh-1"}}`, false)
	epReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex", body)
	epReq.Header.Set("Content-Type", ct)
	epReq.Header.Set("X-Webhook-Secret", "wh-secret")
	epRec := httptest.NewRecorder()
	h.ServeHTTP(epRec, epReq)
	var epResp struct {
		Accepted bool     `json:"accepted"`
		ItemIDs  []string `json:"item_ids"`
	}
	if err := json.Unmarshal(epRec.Body.Bytes(), &epResp); err != nil {
		t.Fatal(err)
	}
	if epRec.Code != http.StatusAccepted || !epResp.Accepted || !reflect.DeepEqual(epResp.ItemIDs, []string{"sh-1"}) {
		t.Fatalf("unexpected episode webhook response (SeasonTrailers=false): %d %s", epRec.Code, epRec.Body.String())
	}

	// Non-library.new event ignored
	jsonReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex?secret=wh-secret", bytes.NewBufferString(`{"event":"media.play","Metadata":{"type":"movie","ratingKey":"m-1"}}`))
	jsonReq.Header.Set("Content-Type", "application/json")
	ignRec := httptest.NewRecorder()
	h.ServeHTTP(ignRec, jsonReq)
	if ignRec.Code != http.StatusAccepted || !strings.Contains(ignRec.Body.String(), `"ignored":true`) {
		t.Fatalf("expected non-library.new ignored, got %d: %s", ignRec.Code, ignRec.Body.String())
	}

	// Unsupported type (track) ignored
	trackReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex?secret=wh-secret", bytes.NewBufferString(`{"event":"library.new","Metadata":{"type":"track","ratingKey":"t-1"}}`))
	trackReq.Header.Set("Content-Type", "application/json")
	trackRec := httptest.NewRecorder()
	h.ServeHTTP(trackRec, trackReq)
	if trackRec.Code != http.StatusAccepted || !strings.Contains(trackRec.Body.String(), `"ignored":true`) {
		t.Fatalf("expected track ignored, got %d: %s", trackRec.Code, trackRec.Body.String())
	}

	// Missing payload / missing ratingKey -> 400
	body, ct = buildMultipart(t, "", true)
	missingPayloadReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex?secret=wh-secret", body)
	missingPayloadReq.Header.Set("Content-Type", ct)
	missingPayloadRec := httptest.NewRecorder()
	h.ServeHTTP(missingPayloadRec, missingPayloadReq)
	if missingPayloadRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing multipart payload, got %d", missingPayloadRec.Code)
	}

	missingIDReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex?secret=wh-secret", bytes.NewBufferString(`{"event":"library.new","Metadata":{"type":"movie"}}`))
	missingIDReq.Header.Set("Content-Type", "application/json")
	missingIDRec := httptest.NewRecorder()
	h.ServeHTTP(missingIDRec, missingIDReq)
	if missingIDRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing ratingKey, got %d", missingIDRec.Code)
	}

	// Drain at least one scanned item notification
	select {
	case <-gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected webhook to trigger background scan")
	}

	// SeasonTrailers=true routes season & episode to both show and season IDs
	seasonSrv, _ := newPlexServer(t, true, "wh-secret")
	sh := seasonSrv.Handler()
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{
			name: "season",
			body: `{"event":"library.new","Metadata":{"type":"season","ratingKey":"se-1","parentRatingKey":"sh-1"}}`,
			want: []string{"sh-1", "se-1"},
		},
		{
			name: "episode",
			body: `{"event":"library.new","Metadata":{"type":"episode","ratingKey":"ep-1","parentRatingKey":"se-1","grandparentRatingKey":"sh-1"}}`,
			want: []string{"sh-1", "se-1"},
		},
		{
			name: "show",
			body: `{"event":"library.new","Metadata":{"type":"show","ratingKey":"sh-1"}}`,
			want: []string{"sh-1"},
		},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex?secret=wh-secret", bytes.NewBufferString(tc.body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		sh.ServeHTTP(rec, req)
		var resp struct {
			Accepted bool     `json:"accepted"`
			ItemIDs  []string `json:"item_ids"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusAccepted || !resp.Accepted || !reflect.DeepEqual(resp.ItemIDs, tc.want) {
			t.Fatalf("%s: got %d %s, want %v", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}

	// ?secret= must not accept SERVICE_API_TOKEN when WEBHOOK_SECRET is unset
	noWHSecretSrv, _ := newPlexServer(t, false, "")
	nwh := noWHSecretSrv.Handler()
	svcQueryReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex?secret=svc-tok", bytes.NewBufferString(`{"event":"library.new","Metadata":{"type":"movie","ratingKey":"m-1"}}`))
	svcQueryReq.Header.Set("Content-Type", "application/json")
	svcQueryRec := httptest.NewRecorder()
	nwh.ServeHTTP(svcQueryRec, svcQueryReq)
	if svcQueryRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when ?secret= uses SERVICE_API_TOKEN, got %d", svcQueryRec.Code)
	}

	// Non-Plex server must not register /api/v1/webhooks/plex and must reject ?secret= on Jellyfin webhook
	jfSrv := NewServer(ServerOptions{Config: config.Config{JellyfinURL: "http://jf:8096", JellyfinAPIKey: "k", WebhookSecret: "wh-secret"}})
	jfRec := httptest.NewRecorder()
	jfReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/plex", bytes.NewBufferString(`{"event":"library.new","Metadata":{"type":"movie","ratingKey":"m-1"}}`))
	jfReq.Header.Set("Content-Type", "application/json")
	jfSrv.Handler().ServeHTTP(jfRec, jfReq)
	if jfRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /api/v1/webhooks/plex on Jellyfin server, got %d", jfRec.Code)
	}
	jfQueryRec := httptest.NewRecorder()
	jfQueryReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/jellyfin?secret=wh-secret", bytes.NewBufferString(`{"NotificationType":"ItemAdded","ItemId":"m-1"}`))
	jfQueryReq.Header.Set("Content-Type", "application/json")
	jfSrv.Handler().ServeHTTP(jfQueryRec, jfQueryReq)
	if jfQueryRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when ?secret= is sent to Jellyfin webhook, got %d", jfQueryRec.Code)
	}
}

type stubSiloJF struct {
	stubAPIJF
}

func (stubSiloJF) GetSystemInfo(_ context.Context) (*jellyfin.SystemInfo, error) {
	return &jellyfin.SystemInfo{ServerName: "Silo", Version: "0.9.0-dev"}, nil
}

func TestHTTPAPISiloStatusAndReadyz(t *testing.T) {
	const siloKey = "silo-secret-api-key"
	srv := newTestServerWithConfig(t, config.Config{
		SiloURL:    "http://silo:8080",
		SiloAPIKey: siloKey,
	}, stubSiloJF{})
	h := srv.Handler()

	readyRec := httptest.NewRecorder()
	h.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if readyRec.Code != http.StatusOK || !strings.Contains(readyRec.Body.String(), `"silo":"ok"`) {
		t.Fatalf("expected /readyz silo ok, got %d: %s", readyRec.Code, readyRec.Body.String())
	}

	stReq := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	stReq.Header.Set("Authorization", "Bearer svc-tok")
	stRec := httptest.NewRecorder()
	h.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status expected 200, got %d: %s", stRec.Code, stRec.Body.String())
	}
	body := stRec.Body.String()
	if !strings.Contains(body, `"silo":{"reachable":true`) || !strings.Contains(body, `"silo_api_key_set":true`) || strings.Contains(body, siloKey) {
		t.Fatalf("unexpected Silo status response: %s", body)
	}
}
