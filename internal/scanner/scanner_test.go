package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
)

type stubInventory struct {
	items []jellyfin.MediaItem
	err   error
}

func (s stubInventory) ListMediaItems(_ context.Context) ([]jellyfin.MediaItem, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.items, nil
}

func (s stubInventory) GetItem(_ context.Context, itemID string) (*jellyfin.MediaItem, error) {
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

type stubQueuer struct {
	queued []jobs.EnqueueRequest
}

func (q *stubQueuer) Enqueue(_ context.Context, req jobs.EnqueueRequest) (database.JobRecord, error) {
	q.queued = append(q.queued, req)
	return database.JobRecord{ID: "job-" + req.ItemID, JellyfinItemID: req.ItemID}, nil
}

func TestScannerDeduplicatesReconcilesDriftAndHandlesOutage(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	duneDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	showDir := filepath.Join(mediaRoot, "Shows", "Severance (2022)")
	for _, d := range []string{duneDir, showDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	showTrailer := filepath.Join(showDir, "trailers", "Official Trailer.mp4")
	if err := os.MkdirAll(filepath.Dir(showTrailer), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(showTrailer, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		JellyfinURL:           "http://localhost:8096",
		JellyfinAPIKey:        "jf-key",
		MediaPath:             mediaRoot,
		ConfigPath:            configDir,
		ListenAddr:            ":7890",
		Concurrency:           1,
		MaxHeight:             1080,
		TrailerDirName:        "trailers",
		TrailerFilename:       "Official Trailer.mp4",
		TrailerLanguages:      []string{"de", "en"},
		TrailerLanguageStrict: true,
		TZ:                    "UTC",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	inv := stubInventory{
		items: []jellyfin.MediaItem{
			// Two versions of the same movie sharing one directory.
			{
				Id:             "dune-1080",
				Name:           "Dune",
				Type:           "Movie",
				DateCreated:    "2026-12-06T12:00:00Z",
				Path:           filepath.Join(duneDir, "Dune (2021) - 1080p.mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{{Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"}},
			},
			{
				Id:             "dune-4k",
				Name:           "Dune",
				Type:           "Movie",
				Path:           filepath.Join(duneDir, "Dune (2021) - 4K.mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{{Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"}},
			},
			// Series already has trailer.
			{
				Id:   "sev-1",
				Name: "Severance",
				Type: "Series",
				Path: showDir,
			},
		},
	}

	q := &stubQueuer{}
	sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)

	// Dry-run should not queue even when QueueMissing=true.
	drySum, err := sc.RunScan(ctx, ScanOptions{DryRun: true, QueueMissing: true, Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if drySum.QueuedCount != 0 || drySum.MissingCount != 2 || drySum.AlreadyPresentCount != 1 {
		t.Fatalf("unexpected dry-run summary: %+v", drySum)
	}

	// Real backfill queues only 1 job for shared Dune folder.
	sum, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "backfill"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.QueuedCount != 1 || sum.SkippedDuplicateDir != 1 {
		t.Fatalf("expected 1 queued and 1 duplicate dir skipped, got %+v", sum)
	}
	if len(q.queued) != 1 || q.queued[0].ItemID != "dune-1080" {
		t.Fatalf("unexpected queued jobs: %+v", q.queued)
	}
	if q.queued[0].Priority != jobs.PriorityBackfill || q.queued[0].ItemDateCreated != "2026-12-06T12:00:00.000000000Z" {
		t.Fatalf("expected PriorityBackfill and normalized ItemDateCreated, got %+v", q.queued[0])
	}
	if !reflect.DeepEqual(q.queued[0].Languages, []string{"de", "en"}) || q.queued[0].StrictLanguage == nil || !*q.queued[0].StrictLanguage {
		t.Fatalf("expected scanner to pass configured language settings, got %+v", q.queued[0])
	}

	// Webhook single-item scan queues missing item with PriorityHigh.
	q.queued = nil
	if _, err := sc.ScanSingleItem(ctx, "dune-1080", true, "webhook"); err != nil {
		t.Fatalf("ScanSingleItem webhook failed: %v", err)
	}
	if len(q.queued) != 1 || q.queued[0].Priority != jobs.PriorityHigh {
		t.Fatalf("expected PriorityHigh for webhook scan, got %+v", q.queued)
	}
	// Webhook scan for item with existing trailer skips it without queuing.
	q.queued = nil
	if whSum, err := sc.ScanSingleItem(ctx, "sev-1", true, "webhook"); err != nil {
		t.Fatalf("ScanSingleItem existing trailer failed: %v", err)
	} else if whSum.QueuedCount != 0 || whSum.AlreadyPresentCount != 1 || len(q.queued) != 0 {
		t.Fatalf("expected item with existing trailer to be skipped, got sum=%+v queued=%+v", whSum, q.queued)
	}

	// Simulate manual deletion of Severance's trailer on disk -> scan must repair DB drift.
	if err := os.Remove(showTrailer); err != nil {
		t.Fatal(err)
	}
	_, err = sc.RunScan(ctx, ScanOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	sevRec, err := db.GetItem(ctx, "sev-1")
	if err != nil {
		t.Fatal(err)
	}
	if sevRec.HasLocalTrailer {
		t.Fatalf("expected DB drift repaired when trailer deleted from disk")
	}

	// Jellyfin outage must preserve inventory and record redacted error.
	outageScanner := New(cfg, db, stubInventory{err: errors.New("connection refused")}, q, cfg.NewRedactor(), nil)
	if _, err := outageScanner.RunScan(ctx, ScanOptions{}); err == nil {
		t.Fatal("expected scan error during Jellyfin outage")
	}
	stats, err := db.GetItemStats(ctx)
	if err != nil || stats.Total != 3 {
		t.Fatalf("expected inventory preserved during Jellyfin outage, got stats=%+v err=%v", stats, err)
	}
}

func TestNewModeBaselinesThenQueuesOnlyNewlyDiscoveredItems(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	for _, name := range []string{"Existing One", "Existing Two", "Brand New"} {
		if err := os.MkdirAll(filepath.Join(mediaRoot, "Movies", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		JellyfinURL:      "http://localhost:8096",
		JellyfinAPIKey:   "jf-key",
		MediaPath:        mediaRoot,
		ConfigPath:       configDir,
		ListenAddr:       ":7890",
		AutoDownloadMode: "new",
		Concurrency:      1,
		MaxHeight:        1080,
		TrailerDirName:   "trailers",
		TrailerFilename:  "Official Trailer.mp4",
		TZ:               "UTC",
	}
	item := func(id, name string) jellyfin.MediaItem {
		return jellyfin.MediaItem{
			Id:   id,
			Name: name,
			Type: "Movie",
			Path: filepath.Join(mediaRoot, "Movies", name, name+".mkv"),
			RemoteTrailers: []jellyfin.RemoteTrailer{{
				Url: "https://www.youtube.com/watch?v=8g18jFHCLXk",
			}},
		}
	}
	inv := &stubInventory{items: []jellyfin.MediaItem{item("old-1", "Existing One"), item("old-2", "Existing Two")}}
	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q := &stubQueuer{}
	sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)

	baseline, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "startup"})
	if err != nil {
		t.Fatal(err)
	}
	if !baseline.EstablishedBaseline || baseline.QueuedCount != 0 || baseline.SkippedNotNew != 2 {
		t.Fatalf("unexpected baseline scan: %+v", baseline)
	}

	inv.items = append([]jellyfin.MediaItem{item("new-1", "Brand New")}, inv.items...)
	q.queued = nil
	second, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	if second.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "new-1" {
		t.Fatalf("expected only the newly discovered item, sum=%+v jobs=%+v", second, q.queued)
	}

	q.queued = nil
	third, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	if third.QueuedCount != 0 || len(q.queued) != 0 {
		t.Fatalf("expected no repeat new-item jobs, sum=%+v jobs=%+v", third, q.queued)
	}

	q.queued = nil
	all, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if all.QueuedCount != 3 || len(q.queued) != 3 {
		t.Fatalf("expected explicit all scan to backfill every missing item, sum=%+v jobs=%+v", all, q.queued)
	}
}

func TestNewModeEdgeCases(t *testing.T) {
	setup := func(t *testing.T, names ...string) (*stubInventory, *stubQueuer, *Scanner, func(id, name string) jellyfin.MediaItem) {
		t.Helper()
		tmp := t.TempDir()
		mediaRoot := filepath.Join(tmp, "data")
		configDir := filepath.Join(tmp, "config")
		for _, name := range names {
			if err := os.MkdirAll(filepath.Join(mediaRoot, "Movies", name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cfg := config.Config{
			JellyfinURL:      "http://localhost:8096",
			JellyfinAPIKey:   "jf-key",
			MediaPath:        mediaRoot,
			ConfigPath:       configDir,
			AutoDownloadMode: "new",
			MaxHeight:        1080,
			TrailerDirName:   "trailers",
			TrailerFilename:  "Official Trailer.mp4",
			TZ:               "UTC",
		}
		db, err := database.Open(context.Background(), cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		inv := &stubInventory{}
		q := &stubQueuer{}
		sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)
		item := func(id, name string) jellyfin.MediaItem {
			return jellyfin.MediaItem{
				Id:   id,
				Name: name,
				Type: "Movie",
				Path: filepath.Join(mediaRoot, "Movies", name, name+".mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{{
					Url: "https://www.youtube.com/watch?v=8g18jFHCLXk",
				}},
			}
		}
		return inv, q, sc, item
	}

	t.Run("pre-baseline webhook does not bypass initial baseline", func(t *testing.T) {
		inv, q, sc, item := setup(t, "Existing One", "Existing Two", "Webhook Arrival")
		inv.items = []jellyfin.MediaItem{
			item("old-1", "Existing One"),
			item("old-2", "Existing Two"),
			item("wh-1", "Webhook Arrival"),
		}
		ctx := context.Background()

		if _, err := sc.ScanSingleItem(ctx, "wh-1", true, "webhook"); err != nil {
			t.Fatal(err)
		}
		if len(q.queued) != 1 || q.queued[0].ItemID != "wh-1" {
			t.Fatalf("expected webhook item queued, got %+v", q.queued)
		}

		q.queued = nil
		baseline, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "startup"})
		if err != nil {
			t.Fatal(err)
		}
		if !baseline.EstablishedBaseline || baseline.QueuedCount != 0 || len(q.queued) != 0 {
			t.Fatalf("expected full baseline scan despite prior webhook item, sum=%+v jobs=%+v", baseline, q.queued)
		}
	})

	t.Run("empty initial library still completes baseline", func(t *testing.T) {
		inv, q, sc, item := setup(t, "First Added")
		ctx := context.Background()

		baseline, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "startup"})
		if err != nil {
			t.Fatal(err)
		}
		if !baseline.EstablishedBaseline || baseline.TotalItems != 0 {
			t.Fatalf("expected empty library to complete baseline, got %+v", baseline)
		}

		inv.items = []jellyfin.MediaItem{item("first-1", "First Added")}
		second, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if second.EstablishedBaseline || second.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "first-1" {
			t.Fatalf("expected first item after empty baseline to queue, sum=%+v jobs=%+v", second, q.queued)
		}
	})

	t.Run("only_new with limit defers remaining new titles", func(t *testing.T) {
		inv, q, sc, item := setup(t, "Existing", "New One", "New Two")
		inv.items = []jellyfin.MediaItem{item("old-1", "Existing")}
		ctx := context.Background()

		if _, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "startup"}); err != nil {
			t.Fatal(err)
		}

		inv.items = []jellyfin.MediaItem{item("new-1", "New One"), item("new-2", "New Two"), item("old-1", "Existing")}
		q.queued = nil
		limited, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Limit: 1, Source: "manual"})
		if err != nil {
			t.Fatal(err)
		}
		if limited.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "new-1" {
			t.Fatalf("expected only first new item queued with limit=1, sum=%+v jobs=%+v", limited, q.queued)
		}

		q.queued = nil
		next, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if next.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "new-2" {
			t.Fatalf("expected deferred second new item to queue on next scan, sum=%+v jobs=%+v", next, q.queued)
		}
	})
}

func TestSeasonScanningBaselineFilteringAndWebhooks(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	seriesDir := filepath.Join(mediaRoot, "Shows", "Severance (2022)")
	s0Dir := filepath.Join(seriesDir, "Season 00")
	s1Dir := filepath.Join(seriesDir, "Season 01")
	s2Dir := filepath.Join(seriesDir, "Season 02")
	noTMDBDir := filepath.Join(mediaRoot, "Shows", "LocalShow")
	noTMDBS1Dir := filepath.Join(noTMDBDir, "Season 01")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	for _, d := range []string{s0Dir, s1Dir, s2Dir, noTMDBS1Dir, movieDir, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("full scan enriches out-of-order seasons skips virtual and specials and respects TMDB requirement", func(t *testing.T) {
		cfg := config.Config{
			JellyfinURL:     "http://localhost:8096",
			JellyfinAPIKey:  "jf-key",
			TMDBAPIKey:      "tmdb-key",
			MediaPath:       mediaRoot,
			ConfigPath:      filepath.Join(tmp, "cfg-full"),
			TrailerDirName:  "trailers",
			TrailerFilename: "Official Trailer.mp4",
			SeasonTrailers:  true,
			TZ:              "UTC",
		}
		ctx := context.Background()
		db, err := database.Open(ctx, cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		inv := &stubInventory{
			items: []jellyfin.MediaItem{
				// Seasons intentionally appear before parent Series.
				{
					Id:           "sev-s1",
					Name:         "Season 1",
					Type:         "Season",
					SeriesId:     "sev-series",
					SeriesName:   "Severance",
					IndexNumber:  intPtr(1),
					LocationType: "FileSystem",
					Path:         s1Dir,
				},
				{
					Id:           "sev-s2",
					Name:         "Season 2",
					Type:         "Season",
					SeriesId:     "sev-series",
					SeriesName:   "Severance",
					IndexNumber:  intPtr(2),
					LocationType: "FileSystem",
					Path:         s2Dir,
				},
				{
					Id:           "sev-s0",
					Name:         "Specials",
					Type:         "Season",
					SeriesId:     "sev-series",
					SeriesName:   "Severance",
					IndexNumber:  intPtr(0),
					LocationType: "FileSystem",
					Path:         s0Dir,
				},
				{
					Id:           "sev-s3-virtual",
					Name:         "Season 3",
					Type:         "Season",
					SeriesId:     "sev-series",
					SeriesName:   "Severance",
					IndexNumber:  intPtr(3),
					LocationType: "Virtual",
					Path:         "",
				},
				{
					Id:          "sev-series",
					Name:        "Severance",
					Type:        "Series",
					Path:        seriesDir,
					ProviderIds: map[string]string{"Tmdb": "95396"},
				},
				{
					Id:          "local-s1",
					Name:        "Season 1",
					Type:        "Season",
					SeriesId:    "local-series",
					SeriesName:  "LocalShow",
					IndexNumber: intPtr(1),
					Path:        noTMDBS1Dir,
				},
				{
					Id:   "local-series",
					Name: "LocalShow",
					Type: "Series",
					Path: noTMDBDir,
				},
			},
		}

		q := &stubQueuer{}
		sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)
		sum, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "all"})
		if err != nil {
			t.Fatal(err)
		}
		// sev-s0 and sev-s3-virtual excluded cleanly; remaining 5 items: sev-s1, sev-s2, sev-series, local-s1, local-series.
		if sum.TotalItems != 5 || sum.QueuedCount != 3 || sum.SkippedNoCandidates != 2 {
			t.Fatalf("unexpected season scan summary: %+v", sum)
		}
		queuedMap := make(map[string]jobs.EnqueueRequest)
		for _, req := range q.queued {
			queuedMap[req.ItemID] = req
		}
		if queuedMap["sev-s1"].ItemName != "Severance - Season 1" || queuedMap["sev-s2"].ItemName != "Severance - Season 2" {
			t.Fatalf("expected display names for queued seasons, got %+v", queuedMap)
		}
		recS1, err := db.GetItem(ctx, "sev-s1")
		if err != nil || recS1.SeriesID != "sev-series" || recS1.SeriesName != "Severance" || recS1.SeasonNumber == nil || *recS1.SeasonNumber != 1 {
			t.Fatalf("unexpected persisted season record: %+v err=%v", recS1, err)
		}
	})

	t.Run("enabling SeasonTrailers on existing new-mode library baselines seasons separately", func(t *testing.T) {
		cfg := config.Config{
			JellyfinURL:      "http://localhost:8096",
			JellyfinAPIKey:   "jf-key",
			TMDBAPIKey:       "tmdb-key",
			MediaPath:        mediaRoot,
			ConfigPath:       filepath.Join(tmp, "cfg-baseline"),
			AutoDownloadMode: "new",
			TrailerDirName:   "trailers",
			TrailerFilename:  "Official Trailer.mp4",
			SeasonTrailers:   false,
			TZ:               "UTC",
		}
		ctx := context.Background()
		db, err := database.Open(ctx, cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		inv := &stubInventory{
			items: []jellyfin.MediaItem{
				{
					Id:          "sev-series",
					Name:        "Severance",
					Type:        "Series",
					Path:        seriesDir,
					ProviderIds: map[string]string{"Tmdb": "95396"},
				},
			},
		}
		q := &stubQueuer{}
		sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)
		base, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "startup"})
		if err != nil {
			t.Fatal(err)
		}
		if !base.EstablishedBaseline || base.QueuedCount != 0 {
			t.Fatalf("unexpected initial baseline: %+v", base)
		}

		// Now enable SeasonTrailers and also add a brand-new Movie + existing Season 1.
		cfg.SeasonTrailers = true
		scSeasons := New(cfg, db, inv, q, cfg.NewRedactor(), nil)
		inv.items = []jellyfin.MediaItem{
			{
				Id:          "dune-new",
				Name:        "Dune",
				Type:        "Movie",
				Path:        filepath.Join(movieDir, "Dune (2021).mkv"),
				ProviderIds: map[string]string{"Tmdb": "438631"},
			},
			{
				Id:          "sev-series",
				Name:        "Severance",
				Type:        "Series",
				Path:        seriesDir,
				ProviderIds: map[string]string{"Tmdb": "95396"},
			},
			{
				Id:          "sev-s1",
				Name:        "Season 1",
				Type:        "Season",
				SeriesId:    "sev-series",
				SeriesName:  "Severance",
				IndexNumber: intPtr(1),
				Path:        s1Dir,
			},
		}
		q.queued = nil
		afterEnable, err := scSeasons.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "startup"})
		if err != nil {
			t.Fatal(err)
		}
		if afterEnable.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "dune-new" {
			t.Fatalf("expected only new movie queued while existing season baselines, got sum=%+v queued=%+v", afterEnable, q.queued)
		}
		if afterEnable.SkippedNotNew != 2 {
			t.Fatalf("expected sev-series + sev-s1 skipped as not new, got %+v", afterEnable)
		}

		// Subsequent scan: adding Season 2 should queue Season 2!
		inv.items = append(inv.items, jellyfin.MediaItem{
			Id:          "sev-s2",
			Name:        "Season 2",
			Type:        "Season",
			SeriesId:    "sev-series",
			SeriesName:  "Severance",
			IndexNumber: intPtr(2),
			Path:        s2Dir,
		})
		q.queued = nil
		nextScan, err := scSeasons.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if nextScan.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "sev-s2" {
			t.Fatalf("expected newly added season-2 queued, got sum=%+v queued=%+v", nextScan, q.queued)
		}
	})

	t.Run("webhook scan respects SeasonTrailers toggle and enriches parent series", func(t *testing.T) {
		ctx := context.Background()
		cfgOff := config.Config{
			JellyfinURL:     "http://localhost:8096",
			JellyfinAPIKey:  "jf-key",
			TMDBAPIKey:      "tmdb-key",
			MediaPath:       mediaRoot,
			ConfigPath:      filepath.Join(tmp, "cfg-wh"),
			TrailerDirName:  "trailers",
			TrailerFilename: "Official Trailer.mp4",
			SeasonTrailers:  false,
			TZ:              "UTC",
		}
		db, err := database.Open(ctx, cfgOff.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		inv := &stubInventory{
			items: []jellyfin.MediaItem{
				{
					Id:          "sev-series",
					Name:        "Severance",
					Type:        "Series",
					Path:        seriesDir,
					ProviderIds: map[string]string{"Tmdb": "95396"},
				},
				{
					Id:          "sev-s1",
					Name:        "Season 1",
					Type:        "Season",
					SeriesId:    "sev-series",
					SeriesName:  "Severance",
					IndexNumber: intPtr(1),
					Path:        s1Dir,
				},
			},
		}
		q := &stubQueuer{}
		scOff := New(cfgOff, db, inv, q, cfgOff.NewRedactor(), nil)
		whOff, err := scOff.ScanSingleItem(ctx, "sev-s1", true, "webhook")
		if err != nil {
			t.Fatal(err)
		}
		if whOff.TotalItems != 0 || whOff.QueuedCount != 0 || len(q.queued) != 0 {
			t.Fatalf("expected webhook season ignored when SeasonTrailers=false, got sum=%+v queued=%+v", whOff, q.queued)
		}

		cfgOn := cfgOff
		cfgOn.SeasonTrailers = true
		scOn := New(cfgOn, db, inv, q, cfgOn.NewRedactor(), nil)
		whOn, err := scOn.ScanSingleItem(ctx, "sev-s1", true, "webhook")
		if err != nil {
			t.Fatal(err)
		}
		if whOn.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "sev-s1" || q.queued[0].Priority != jobs.PriorityHigh {
			t.Fatalf("expected webhook season queued with PriorityHigh when SeasonTrailers=true, got sum=%+v queued=%+v", whOn, q.queued)
		}
	})
}

func TestScannerAllModeDeduplicationAndRescans(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	movieDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	showDir := filepath.Join(mediaRoot, "Shows", "Severance (2022)")
	for _, d := range []string{
		filepath.Join(movieDir, "trailers"),
		filepath.Join(showDir, "trailers"),
		configDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-populate:
	// 1. Legacy/manual trailer on movieDir + a token-tagged file without DB row.
	manualMovieTrailer := filepath.Join(movieDir, "Dune (2021)-trailer.mp4")
	if err := os.WriteFile(manualMovieTrailer, []byte("manual"), 0o644); err != nil {
		t.Fatal(err)
	}
	taggedOnDiskOnly := filepath.Join(movieDir, "trailers", "Official Trailer [youtube-8g18jFHCLXk].mp4")
	if err := os.WriteFile(taggedOnDiskOnly, []byte("yt1"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2. Legacy untagged file on showDir tracked in downloaded_trailers.
	legacyShowTrailer := filepath.Join(showDir, "trailers", "Official Trailer.mp4")
	if err := os.WriteFile(legacyShowTrailer, []byte("legacy-show"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "jf-key",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		ListenAddr:          ":7890",
		Concurrency:         1,
		MaxHeight:           1080,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeAll,
		TZ:                  "UTC",
	}

	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.UpsertDownloadedTrailer(ctx, database.DownloadedTrailerRecord{
		JellyfinItemID: "sev-1",
		TrailerKey:     "youtube:xEQP4VVuyrY",
		Provider:       "youtube",
		VideoID:        "xEQP4VVuyrY",
		YouTubeVideoID: "xEQP4VVuyrY",
		CandidateURL:   "https://www.youtube.com/watch?v=xEQP4VVuyrY",
		FinalMediaPath: legacyShowTrailer,
	}); err != nil {
		t.Fatal(err)
	}

	inv := &stubInventory{
		items: []jellyfin.MediaItem{
			{
				Id:   "dune-1",
				Name: "Dune",
				Type: "Movie",
				Path: filepath.Join(movieDir, "Dune (2021).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Official Trailer", Url: "https://www.youtube.com/watch?v=8g18jFHCLXk"},
					{Name: "Official Trailer Mirror", Url: "https://youtu.be/8g18jFHCLXk"}, // duplicate
					{Name: "Trailer 2", Url: "https://vimeo.com/1084537"},
					{Name: "Trailer 2 Mirror", Url: "https://player.vimeo.com/video/1084537"}, // duplicate
				},
			},
			{
				Id:   "sev-1",
				Name: "Severance",
				Type: "Series",
				Path: showDir,
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Season 1 Trailer", Url: "https://www.youtube.com/watch?v=xEQP4VVuyrY"}, // already in legacy DB
					{Name: "Inside Look", Url: "https://www.youtube.com/watch?v=SECOND12345"},
				},
			},
		},
	}

	q := &stubQueuer{}
	sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)

	// 1. Rescan in all mode adds ONLY missing trailers (vimeo:1084537 for dune-1, youtube:SECOND12345 for sev-1).
	sum, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.MissingCount != 2 || sum.MissingTrailersCount != 2 || sum.QueuedCount != 2 || len(q.queued) != 2 {
		t.Fatalf("expected 2 missing items / 2 missing trailers queued, got sum=%+v queued=%+v", sum, q.queued)
	}
	if q.queued[0].ItemID != "dune-1" || q.queued[0].TrailerKey != "vimeo:1084537" {
		t.Fatalf("unexpected first queued job: %+v", q.queued[0])
	}
	if q.queued[1].ItemID != "sev-1" || q.queued[1].TrailerKey != "youtube:SECOND12345" {
		t.Fatalf("unexpected second queued job: %+v", q.queued[1])
	}

	// 2. Override to best mode on the same items skips both since local trailers already exist.
	q.queued = nil
	bestSum, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, TrailerDownloadMode: config.TrailerDownloadModeBest, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if bestSum.AlreadyPresentCount != 2 || bestSum.QueuedCount != 0 || len(q.queued) != 0 {
		t.Fatalf("expected best mode override to skip items with existing local trailers, got sum=%+v queued=%+v", bestSum, q.queued)
	}

	// 3. Record both queued trailers as downloaded on disk, then verify Jellyfin gaining a new trailer queues ONLY the new one in OnlyNew mode.
	duneVimeoPath := filepath.Join(movieDir, "trailers", "Trailer 2 [vimeo-1084537].mp4")
	sevSecondPath := filepath.Join(showDir, "trailers", "Inside Look [youtube-SECOND12345].mp4")
	for _, rec := range []database.DownloadedTrailerRecord{
		{
			JellyfinItemID: "dune-1",
			TrailerKey:     "vimeo:1084537",
			Provider:       "vimeo",
			VideoID:        "1084537",
			CandidateURL:   "https://vimeo.com/1084537",
			FinalMediaPath: duneVimeoPath,
		},
		{
			JellyfinItemID: "sev-1",
			TrailerKey:     "youtube:SECOND12345",
			Provider:       "youtube",
			VideoID:        "SECOND12345",
			YouTubeVideoID: "SECOND12345",
			CandidateURL:   "https://www.youtube.com/watch?v=SECOND12345",
			FinalMediaPath: sevSecondPath,
		},
	} {
		if err := os.WriteFile(rec.FinalMediaPath, []byte("ok"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertDownloadedTrailer(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetScanMetadata(ctx, "baseline_completed", "done"); err != nil {
		t.Fatal(err)
	}

	inv.items[0].RemoteTrailers = append(inv.items[0].RemoteTrailers, jellyfin.RemoteTrailer{
		Name: "Final Trailer",
		Url:  "https://www.youtube.com/watch?v=THIRD123456",
	})

	q.queued = nil
	onlyNewSum, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	if onlyNewSum.AlreadyPresentCount != 1 || onlyNewSum.MissingCount != 1 || onlyNewSum.QueuedCount != 1 || len(q.queued) != 1 {
		t.Fatalf("expected OnlyNew scan to queue newly added remote trailer on known item, got sum=%+v queued=%+v", onlyNewSum, q.queued)
	}
	if q.queued[0].ItemID != "dune-1" || q.queued[0].TrailerKey != "youtube:THIRD123456" {
		t.Fatalf("unexpected newly added trailer job: %+v", q.queued[0])
	}

	// 4. Delete one of Severance's local trailers from disk -> full scan repairs DB drift and queues ONLY the deleted trailer.
	if err := os.Remove(sevSecondPath); err != nil {
		t.Fatal(err)
	}
	q.queued = nil
	repairSum, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if len(q.queued) != 2 {
		t.Fatalf("expected dune THIRD123456 and deleted sev SECOND12345 queued, got %+v (sum=%+v)", q.queued, repairSum)
	}
	sevDL, err := db.ListDownloadedTrailers(ctx, "sev-1")
	if err != nil || len(sevDL) != 1 || sevDL[0].TrailerKey != "youtube:xEQP4VVuyrY" {
		t.Fatalf("expected deleted trailer row pruned from downloaded_trailers, got %+v err=%v", sevDL, err)
	}

	// 5. Deleting Severance's remaining trailer and running a best-mode scan also prunes its stale downloaded_trailers row.
	if err := os.Remove(legacyShowTrailer); err != nil {
		t.Fatal(err)
	}
	q.queued = nil
	if _, err := sc.RunScan(ctx, ScanOptions{QueueMissing: false, TrailerDownloadMode: config.TrailerDownloadModeBest, Source: "manual"}); err != nil {
		t.Fatal(err)
	}
	sevDL, err = db.ListDownloadedTrailers(ctx, "sev-1")
	if err != nil || len(sevDL) != 0 {
		t.Fatalf("expected best-mode scan to prune deleted trailer row from downloaded_trailers, got %+v err=%v", sevDL, err)
	}
}

func TestScannerOnlyNewLimitAndPendingRemoteTrailerDeferral(t *testing.T) {
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	for _, name := range []string{"Existing", "MultiNew", "KnownPending"} {
		if err := os.MkdirAll(filepath.Join(mediaRoot, "Movies", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		JellyfinURL:         "http://localhost:8096",
		JellyfinAPIKey:      "jf-key",
		MediaPath:           mediaRoot,
		ConfigPath:          configDir,
		AutoDownloadMode:    "new",
		MaxHeight:           1080,
		TrailerDirName:      "trailers",
		TrailerFilename:     "Official Trailer.mp4",
		TrailerDownloadMode: config.TrailerDownloadModeAll,
		TZ:                  "UTC",
	}
	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	inv := &stubInventory{
		items: []jellyfin.MediaItem{
			{
				Id:   "base-1",
				Name: "Existing",
				Type: "Movie",
				Path: filepath.Join(mediaRoot, "Movies", "Existing", "Existing.mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Base Trailer", Url: "https://www.youtube.com/watch?v=BASE0000001"},
				},
			},
			{
				Id:   "known-pending",
				Name: "KnownPending",
				Type: "Movie",
				Path: filepath.Join(mediaRoot, "Movies", "KnownPending", "KnownPending.mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{
					{Name: "Trailer 1", Url: "https://www.youtube.com/watch?v=KP000000001"},
				},
			},
		},
	}
	q := &stubQueuer{}
	sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)

	// 1. Baseline existing library.
	if _, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Source: "startup"}); err != nil {
		t.Fatal(err)
	}

	// 2. Add a brand-new multi-trailer movie AND add a second trailer to known-pending (which still has hasLocal == false).
	inv.items = append(inv.items, jellyfin.MediaItem{
		Id:   "multi-new",
		Name: "MultiNew",
		Type: "Movie",
		Path: filepath.Join(mediaRoot, "Movies", "MultiNew", "MultiNew.mkv"),
		RemoteTrailers: []jellyfin.RemoteTrailer{
			{Name: "Trailer 1", Url: "https://www.youtube.com/watch?v=MN000000001"},
			{Name: "Trailer 2", Url: "https://www.youtube.com/watch?v=MN000000002"},
		},
	})
	inv.items[1].RemoteTrailers = append(inv.items[1].RemoteTrailers, jellyfin.RemoteTrailer{
		Name: "New Trailer 2",
		Url:  "https://www.youtube.com/watch?v=KP000000002",
	})

	// Limit=1 queues only known-pending's newly added trailer; multi-new is deferred completely (not upserted).
	q.queued = nil
	s1, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Limit: 1, Source: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	if s1.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "known-pending" || q.queued[0].TrailerKey != "youtube:KP000000002" {
		t.Fatalf("expected known-pending's newly added trailer queued even when hasLocal=false, got sum=%+v queued=%+v", s1, q.queued)
	}

	// Next scan with Limit=1 queues MultiNew's first trailer and defers its second trailer.
	q.queued = nil
	s2, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Limit: 1, Source: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	if s2.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "multi-new" || q.queued[0].TrailerKey != "youtube:MN000000001" {
		t.Fatalf("expected MultiNew trailer 1 queued, got sum=%+v queued=%+v", s2, q.queued)
	}

	// Third scan with Limit=1 still sees MultiNew's deferred trailer 2 as unqueued and queues it!
	q.queued = nil
	s3, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, OnlyNew: true, Limit: 1, Source: "scheduled"})
	if err != nil {
		t.Fatal(err)
	}
	if s3.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "multi-new" || q.queued[0].TrailerKey != "youtube:MN000000002" {
		t.Fatalf("expected deferred MultiNew trailer 2 queued on next OnlyNew scan, got sum=%+v queued=%+v", s3, q.queued)
	}
}

func TestScanWindowsLibrary(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Example")
	if err := os.MkdirAll(filepath.Join(dir, "trailers"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trailers", "Official Trailer.mp4"), []byte("ok"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFromEnv(func(key string) string {
		return map[string]string{"JELLYFIN_URL": "http://localhost:8096", "JELLYFIN_API_KEY": "test", "CONFIG_PATH": root, "MEDIA_PATH": root, "MEDIA_PATH_MAPPINGS": "D:/Media=" + root}[key]
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := database.Open(ctx, cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	item := jellyfin.MediaItem{Id: "example", Name: "Example", Type: "Movie", Path: `D:\Media\Example\movie.mkv`}
	sc := New(cfg, db, stubInventory{items: []jellyfin.MediaItem{item}}, &stubQueuer{}, cfg.NewRedactor(), nil)
	sum, err := sc.RunScan(ctx, ScanOptions{Source: "test"})
	if err != nil || sum.AlreadyPresentCount != 1 {
		t.Fatalf("scan: %+v, %v", sum, err)
	}
	rec, err := db.GetItem(ctx, item.Id)
	if err != nil || rec == nil || rec.Path != item.Path || rec.MediaDir != dir {
		t.Fatalf("stored item: %+v, %v", rec, err)
	}
}

func TestScannerSkipsPermanentFailuresAndRecoversAppropriately(t *testing.T) {
	ctx := context.Background()
	newCfg := func(mediaRoot, configDir, mode string) config.Config {
		return config.Config{
			JellyfinURL:         "http://localhost:8096",
			JellyfinAPIKey:      "jf-key",
			MediaPath:           mediaRoot,
			ConfigPath:          configDir,
			TrailerDirName:      "trailers",
			TrailerFilename:     "Official Trailer.mp4",
			TrailerDownloadMode: mode,
			MaxHeight:           1080,
			TZ:                  "UTC",
		}
	}
	seedPermFail := func(t *testing.T, db *database.DB, id, itemID, key, mode, errMsg string) {
		t.Helper()
		if _, err := db.CreateJob(ctx, database.JobRecord{
			ID: id, JellyfinItemID: itemID, ItemName: itemID, ItemType: "Movie",
			TrailerKey: key, DownloadMode: mode,
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.FailJob(ctx, id, errMsg, string(downloader.ErrorClassPermanent)); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("all mode skips permanent remote failures indefinitely without consuming limit", func(t *testing.T) {
		tmp := t.TempDir()
		mediaRoot := filepath.Join(tmp, "data")
		configDir := filepath.Join(tmp, "config")
		mvRemote := filepath.Join(mediaRoot, "Movies", "RemoteMovie (2024)")
		mvLocal := filepath.Join(mediaRoot, "Movies", "LocalMovie (2024)")
		for _, d := range []string{mvRemote, mvLocal, configDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		cfg := newCfg(mediaRoot, configDir, config.TrailerDownloadModeAll)
		db, err := database.Open(ctx, cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		seedPermFail(t, db, "j-priv", "mv-remote", "youtube:PRIV0000001", config.TrailerDownloadModeAll, "ERROR: [youtube] PRIV0000001: Private video. If the owner of this video has granted you access, please sign in.")
		seedPermFail(t, db, "j-ro", "mv-local", "youtube:RO000000001", config.TrailerDownloadModeAll, downloader.ErrReadOnlyDestination.Error())

		inv := &stubInventory{
			items: []jellyfin.MediaItem{
				{
					Id: "mv-remote", Name: "RemoteMovie", Type: "Movie",
					Path: filepath.Join(mvRemote, "RemoteMovie (2024).mkv"),
					RemoteTrailers: []jellyfin.RemoteTrailer{
						{Name: "Private", Url: "https://www.youtube.com/watch?v=PRIV0000001"},
						{Name: "Public", Url: "https://www.youtube.com/watch?v=PUBL0000002"},
						{Name: "New", Url: "https://www.youtube.com/watch?v=NEW00000003"},
					},
				},
				{
					Id: "mv-local", Name: "LocalMovie", Type: "Movie",
					Path:           filepath.Join(mvLocal, "LocalMovie (2024).mkv"),
					RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "ReadOnly", Url: "https://www.youtube.com/watch?v=RO000000001"}},
				},
			},
		}
		q := &stubQueuer{}
		sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)
		base := time.Now().UTC()
		sc.nowFn = func() time.Time { return base.Add(30 * 24 * time.Hour) }

		// Limit=1: PRIV0000001 must be skipped without consuming limit, queuing PUBL0000002.
		s1, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Limit: 1, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if s1.SkippedPermanentFailure != 1 || s1.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].TrailerKey != "youtube:PUBL0000002" {
			t.Fatalf("expected private trailer skipped without consuming limit and PUBL0000002 queued, got sum=%+v queued=%+v", s1, q.queued)
		}

		// Full scan (no limit): PRIV0000001 still skipped 30 days later; PUBL, NEW, and read-only RO are queued.
		q.queued = nil
		s2, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if s2.SkippedPermanentFailure != 1 || s2.QueuedCount != 3 {
			t.Fatalf("expected 1 skipped permanent failure and 3 queued (PUBL, NEW, RO), got sum=%+v queued=%+v", s2, q.queued)
		}
		gotKeys := make(map[string]bool)
		for _, req := range q.queued {
			gotKeys[req.TrailerKey] = true
		}
		for _, want := range []string{"youtube:PUBL0000002", "youtube:NEW00000003", "youtube:RO000000001"} {
			if !gotKeys[want] {
				t.Fatalf("expected %s queued, got %+v", want, q.queued)
			}
		}

		// Manual download succeeds later (completed job); next scan with trailer absent from disk queues it again.
		if _, err := db.CreateJob(ctx, database.JobRecord{
			ID: "j-priv-manual", JellyfinItemID: "mv-remote", ItemName: "RemoteMovie", ItemType: "Movie",
			TrailerKey: "youtube:PRIV0000001", DownloadMode: config.TrailerDownloadModeAll,
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateJobState(ctx, "j-priv-manual", database.JobStateCompleted, "https://www.youtube.com/watch?v=PRIV0000001", "PRIV0000001", ""); err != nil {
			t.Fatal(err)
		}
		q.queued = nil
		s3, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if s3.SkippedPermanentFailure != 0 || s3.QueuedCount != 4 {
			t.Fatalf("expected completed manual job to clear permanent failure skip, got sum=%+v queued=%+v", s3, q.queued)
		}
	})

	t.Run("best mode skips permanent discovery failures for 7 days unless remote trailers change or error is local", func(t *testing.T) {
		tmp := t.TempDir()
		mediaRoot := filepath.Join(tmp, "data")
		configDir := filepath.Join(tmp, "config")
		mvDisc := filepath.Join(mediaRoot, "Movies", "DiscoveryMovie (2024)")
		mvLocal := filepath.Join(mediaRoot, "Movies", "LocalDiscovery (2024)")
		for _, d := range []string{mvDisc, mvLocal, configDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		cfg := newCfg(mediaRoot, configDir, config.TrailerDownloadModeBest)
		db, err := database.Open(ctx, cfg.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		inv := &stubInventory{
			items: []jellyfin.MediaItem{
				{
					Id: "mv-disc", Name: "DiscoveryMovie", Type: "Movie",
					Path:           filepath.Join(mvDisc, "DiscoveryMovie (2024).mkv"),
					RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Trailer 1", Url: "https://www.youtube.com/watch?v=DISC0000001"}},
				},
			},
		}
		q := &stubQueuer{}
		sc := New(cfg, db, inv, q, cfg.NewRedactor(), nil)
		base := time.Now().UTC()
		sc.nowFn = func() time.Time { return base }

		if _, err := sc.RunScan(ctx, ScanOptions{DryRun: true, Source: "initial"}); err != nil {
			t.Fatal(err)
		}
		seedPermFail(t, db, "j-disc-fail", "mv-disc", "", config.TrailerDownloadModeBest, "no suitable trailer candidate found")

		// Day 6: still within 7-day cooldown -> skipped.
		q.queued = nil
		sc.nowFn = func() time.Time { return base.Add(6 * 24 * time.Hour) }
		sDay6, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if sDay6.SkippedPermanentFailure != 1 || sDay6.QueuedCount != 0 || len(q.queued) != 0 {
			t.Fatalf("expected discovery failure skipped on day 6, got sum=%+v queued=%+v", sDay6, q.queued)
		}

		// Day 2 with a new URL added to RemoteTrailers -> re-queued immediately.
		inv.items[0].RemoteTrailers = append(inv.items[0].RemoteTrailers, jellyfin.RemoteTrailer{
			Name: "Trailer 2",
			Url:  "https://www.youtube.com/watch?v=DISC0000002",
		})
		q.queued = nil
		sc.nowFn = func() time.Time { return base.Add(2 * 24 * time.Hour) }
		sNewURL, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if sNewURL.SkippedPermanentFailure != 0 || sNewURL.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "mv-disc" {
			t.Fatalf("expected new RemoteTrailer to bypass discovery cooldown immediately, got sum=%+v queued=%+v", sNewURL, q.queued)
		}

		// Day 7 + 1m with unchanged RemoteTrailers -> retried automatically.
		q.queued = nil
		sc.nowFn = func() time.Time { return base.Add(7*24*time.Hour + time.Minute) }
		sAfterCooldown, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if sAfterCooldown.SkippedPermanentFailure != 0 || sAfterCooldown.QueuedCount != 1 || len(q.queued) != 1 {
			t.Fatalf("expected discovery failure retried after 7-day cooldown, got sum=%+v queued=%+v", sAfterCooldown, q.queued)
		}

		// Local destination permanent failure ("permission denied") is NOT skipped even within 7 days.
		inv.items = []jellyfin.MediaItem{
			{
				Id: "mv-local", Name: "LocalDiscovery", Type: "Movie",
				Path:           filepath.Join(mvLocal, "LocalDiscovery (2024).mkv"),
				RemoteTrailers: []jellyfin.RemoteTrailer{{Name: "Trailer 1", Url: "https://www.youtube.com/watch?v=LOCL0000001"}},
			},
		}
		seedPermFail(t, db, "j-local-fail", "mv-local", "", config.TrailerDownloadModeBest, "permission denied")
		q.queued = nil
		sc.nowFn = func() time.Time { return base.Add(time.Hour) }
		sLocal, err := sc.RunScan(ctx, ScanOptions{QueueMissing: true, Source: "scheduled"})
		if err != nil {
			t.Fatal(err)
		}
		if sLocal.SkippedPermanentFailure != 0 || sLocal.QueuedCount != 1 || len(q.queued) != 1 || q.queued[0].ItemID != "mv-local" {
			t.Fatalf("expected local destination failure to remain retryable on scan, got sum=%+v queued=%+v", sLocal, q.queued)
		}
	})
}
