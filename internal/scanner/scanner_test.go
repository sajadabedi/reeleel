package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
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
