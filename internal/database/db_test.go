package database

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestDatabaseMigrationsDedupAndRecovery(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "trailers.db")

	db, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	// Upsert item and query missing filter.
	err = db.UpsertItem(ctx, ItemRecord{
		JellyfinID:      "item-1",
		Name:            "Sintel",
		OriginalTitle:   "Sintel Orig",
		Type:            "Movie",
		ProductionYear:  2010,
		Path:            "/data/Movies/Sintel (2010)/Sintel (2010).mkv",
		MediaDir:        "/data/Movies/Sintel (2010)",
		ProviderIds:     map[string]string{"Tmdb": "45745"},
		RemoteTrailers:  []RemoteTrailerRecord{{Name: "Official Trailer", Url: "https://example.com/t.mp4"}},
		HasLocalTrailer: false,
	})
	if err != nil {
		t.Fatalf("UpsertItem failed: %v", err)
	}

	missing := true
	items, err := db.ListItems(ctx, ItemFilter{Missing: &missing})
	if err != nil || len(items) != 1 || items[0].JellyfinID != "item-1" || items[0].OriginalTitle != "Sintel Orig" {
		t.Fatalf("unexpected missing items result: %+v, err=%v", items, err)
	}

	// Create job and test deduplication constraint.
	now := time.Now().UTC()
	_, err = db.CreateJob(ctx, JobRecord{
		ID:             "job-1",
		JellyfinItemID: "item-1",
		ItemName:       "Sintel",
		ItemType:       "Movie",
		MaxHeight:      1080,
		Languages:      []string{"de", "en"},
		StrictLanguage: true,
		NextAttemptAt:  now,
		Source:         "auto",
	})
	if err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	_, err = db.CreateJob(ctx, JobRecord{
		ID:             "job-dup",
		JellyfinItemID: "item-1",
		ItemName:       "Sintel",
		ItemType:       "Movie",
	})
	if !errors.Is(err, ErrActiveJobExists) {
		t.Fatalf("expected ErrActiveJobExists, got %v", err)
	}

	// Claim and move to downloading, then simulate restart recovery.
	claimed, err := db.ClaimNextReadyJob(ctx, now.Add(time.Second))
	if err != nil {
		t.Fatalf("ClaimNextReadyJob failed: %v", err)
	}
	if claimed.State != JobStateProbing || claimed.AttemptCount != 1 {
		t.Fatalf("unexpected claimed job: %+v", claimed)
	}
	if err := db.UpdateJobState(ctx, claimed.ID, JobStateDownloading, "https://example.com/t.mp4", "", ""); err != nil {
		t.Fatalf("UpdateJobState failed: %v", err)
	}

	// Re-open DB to simulate process restart.
	_ = db.Close()
	db2, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("re-Open failed: %v", err)
	}
	defer db2.Close()

	recovered, err := db2.RecoverInterruptedJobs(ctx)
	if err != nil {
		t.Fatalf("RecoverInterruptedJobs failed: %v", err)
	}
	if len(recovered) != 1 || recovered[0].ID != "job-1" || recovered[0].State != JobStateQueued {
		t.Fatalf("unexpected recovered jobs: %+v", recovered)
	}
	if !reflect.DeepEqual(recovered[0].Languages, []string{"de", "en"}) || !recovered[0].StrictLanguage {
		t.Fatalf("expected job language settings preserved across recovery, got %+v", recovered[0])
	}

	// Record and read DownloadedTrailer with language.
	if err := db2.UpsertDownloadedTrailer(ctx, DownloadedTrailerRecord{
		JellyfinItemID: "item-1",
		CandidateURL:   "https://example.com/t.mp4",
		FinalMediaPath: "/data/Movies/Sintel (2010)/trailers/Official Trailer.mp4",
		Language:       "de",
		Width:          1920,
		Height:         1080,
	}); err != nil {
		t.Fatalf("UpsertDownloadedTrailer failed: %v", err)
	}
	gotDL, err := db2.GetDownloadedTrailer(ctx, "item-1")
	if err != nil || gotDL.Language != "de" {
		t.Fatalf("GetDownloadedTrailer got %+v err=%v, want language=de", gotDL, err)
	}

	// Complete job, then verify a second job for same item can now be created (e.g. force=true).
	if err := db2.UpdateJobState(ctx, "job-1", JobStateCompleted, "", "", "/data/Movies/Sintel (2010)/trailers/Official Trailer.mp4"); err != nil {
		t.Fatalf("UpdateJobState completed failed: %v", err)
	}
	if _, err := db2.CreateJob(ctx, JobRecord{
		ID:             "job-2",
		JellyfinItemID: "item-1",
		ItemName:       "Sintel",
		ItemType:       "Movie",
		Force:          true,
	}); err != nil {
		t.Fatalf("expected new job allowed after completion, got %v", err)
	}
}

func TestClaimNextReadyJobPrioritizesLatestAndHighPriority(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "priority.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	now := time.Now().UTC()
	jobsToCreate := []JobRecord{
		{
			ID:              "job-old-backfill",
			JellyfinItemID:  "old-1",
			ItemName:        "Old Movie",
			ItemType:        "Movie",
			Priority:        0,
			ItemDateCreated: "2024-01-01T00:00:00.000000000Z",
			NextAttemptAt:   now.Add(-10 * time.Second),
			Source:          "scheduled",
		},
		{
			ID:              "job-new-backfill",
			JellyfinItemID:  "new-1",
			ItemName:        "New Movie",
			ItemType:        "Movie",
			Priority:        0,
			ItemDateCreated: "2026-12-07T12:00:00.000000000Z",
			NextAttemptAt:   now,
			Source:          "scheduled",
		},
		{
			ID:              "job-manual-priority",
			JellyfinItemID:  "manual-1",
			ItemName:        "Manual Override",
			ItemType:        "Movie",
			Priority:        100,
			ItemDateCreated: "2020-01-01T00:00:00.000000000Z",
			NextAttemptAt:   now,
			Source:          "manual",
		},
	}
	for _, j := range jobsToCreate {
		if _, err := db.CreateJob(ctx, j); err != nil {
			t.Fatalf("CreateJob(%s) failed: %v", j.ID, err)
		}
	}

	wantOrder := []string{"job-manual-priority", "job-new-backfill", "job-old-backfill"}
	for i, wantID := range wantOrder {
		claimed, err := db.ClaimNextReadyJob(ctx, now.Add(time.Second))
		if err != nil {
			t.Fatalf("claim #%d failed: %v", i, err)
		}
		if claimed.ID != wantID {
			t.Fatalf("claim #%d got %q, want %q", i, claimed.ID, wantID)
		}
	}
}

func TestSeasonItemsPersistenceFilteringAndStats(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "seasons.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	intPtr := func(v int) *int { return &v }

	items := []ItemRecord{
		{JellyfinID: "series-1", Name: "Severance", Type: "Series", Path: "/data/Shows/Severance", MediaDir: "/data/Shows/Severance", HasLocalTrailer: true},
		{JellyfinID: "season-0", Name: "Specials", Type: "Season", Path: "/data/Shows/Severance/Season 00", MediaDir: "/data/Shows/Severance/Season 00", SeriesID: "series-1", SeriesName: "Severance", SeasonNumber: intPtr(0)},
		{JellyfinID: "season-1", Name: "Season 1", Type: "Season", Path: "/data/Shows/Severance/Season 01", MediaDir: "/data/Shows/Severance/Season 01", SeriesID: "series-1", SeriesName: "Severance", SeasonNumber: intPtr(1)},
		{JellyfinID: "season-2", Name: "Season 2", Type: "Season", Path: "/data/Shows/Severance/Season 02", MediaDir: "/data/Shows/Severance/Season 02", SeriesID: "series-1", SeriesName: "Severance", HasLocalTrailer: true},
	}

	for _, it := range items {
		if err := db.UpsertItem(ctx, it); err != nil {
			t.Fatalf("UpsertItem(%s) failed: %v", it.JellyfinID, err)
		}
	}

	gotS0, err := db.GetItem(ctx, "season-0")
	if err != nil {
		t.Fatalf("GetItem(season-0) failed: %v", err)
	}
	if gotS0.SeasonNumber == nil || *gotS0.SeasonNumber != 0 || gotS0.SeriesID != "series-1" || gotS0.SeriesName != "Severance" {
		t.Fatalf("unexpected season-0 record: %+v", gotS0)
	}

	gotS2, err := db.GetItem(ctx, "season-2")
	if err != nil {
		t.Fatalf("GetItem(season-2) failed: %v", err)
	}
	if gotS2.SeasonNumber != nil {
		t.Fatalf("expected nil SeasonNumber for season-2, got %d", *gotS2.SeasonNumber)
	}

	seasonList, err := db.ListItems(ctx, ItemFilter{Type: "Season"})
	if err != nil {
		t.Fatalf("ListItems(type=Season) failed: %v", err)
	}
	if len(seasonList) != 3 {
		t.Fatalf("expected 3 Season items, got %d", len(seasonList))
	}

	bySeriesQuery, err := db.ListItems(ctx, ItemFilter{Query: "severance"})
	if err != nil {
		t.Fatalf("ListItems(q=severance) failed: %v", err)
	}
	if len(bySeriesQuery) != 4 {
		t.Fatalf("expected Series + 3 Seasons matching series_name query, got %d", len(bySeriesQuery))
	}

	stats, err := db.GetItemStats(ctx)
	if err != nil {
		t.Fatalf("GetItemStats failed: %v", err)
	}
	if stats.Total != 4 || stats.Series != 1 || stats.Seasons != 3 || stats.WithTrailer != 2 || stats.Missing != 2 {
		t.Fatalf("unexpected ItemStats: %+v", stats)
	}
}
