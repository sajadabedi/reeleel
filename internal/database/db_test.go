package database

import (
	"context"
	"database/sql"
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

func TestMultiTrailerPersistenceJobsAndV4Migration(t *testing.T) {
	ctx := context.Background()

	t.Run("multiple downloaded trailers and active jobs per item", func(t *testing.T) {
		db, err := Open(ctx, filepath.Join(t.TempDir(), "multi.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		now := time.Now().UTC()
		_, err = db.CreateJob(ctx, JobRecord{
			ID:             "job-yt-1",
			JellyfinItemID: "mv-1",
			ItemName:       "Dune",
			ItemType:       "Movie",
			CandidateURL:   "https://www.youtube.com/watch?v=8g18jFHCLXk",
			YouTubeVideoID: "8g18jFHCLXk",
			TrailerKey:     "youtube:8g18jFHCLXk",
			TrailerName:    "Official Trailer",
			DownloadMode:   "all",
			NextAttemptAt:  now,
		})
		if err != nil {
			t.Fatalf("CreateJob 1 failed: %v", err)
		}
		_, err = db.CreateJob(ctx, JobRecord{
			ID:             "job-vm-2",
			JellyfinItemID: "mv-1",
			ItemName:       "Dune",
			ItemType:       "Movie",
			CandidateURL:   "https://vimeo.com/1084537",
			TrailerKey:     "vimeo:1084537",
			TrailerName:    "Teaser Trailer",
			DownloadMode:   "all",
			NextAttemptAt:  now.Add(time.Second),
		})
		if err != nil {
			t.Fatalf("expected second active job with distinct trailer_key to succeed, got %v", err)
		}
		_, err = db.CreateJob(ctx, JobRecord{
			ID:             "job-dup-yt",
			JellyfinItemID: "mv-1",
			ItemName:       "Dune",
			ItemType:       "Movie",
			TrailerKey:     "youtube:8g18jFHCLXk",
			DownloadMode:   "all",
		})
		if !errors.Is(err, ErrActiveJobExists) {
			t.Fatalf("expected ErrActiveJobExists for duplicate (item, trailer_key), got %v", err)
		}

		// Cross-mode conflicts: active all-mode jobs block both best-mode and discovery (empty trailer_key) jobs.
		if _, err := db.CreateJob(ctx, JobRecord{
			ID:             "job-best-blocked",
			JellyfinItemID: "mv-1",
			ItemName:       "Dune",
			ItemType:       "Movie",
			TrailerKey:     "youtube:NEW12345678",
			DownloadMode:   "best",
		}); !errors.Is(err, ErrActiveJobExists) {
			t.Fatalf("expected active all-mode job to block best-mode job, got %v", err)
		}
		if _, err := db.CreateJob(ctx, JobRecord{
			ID:             "job-disc-blocked",
			JellyfinItemID: "mv-1",
			ItemName:       "Dune",
			ItemType:       "Movie",
			TrailerKey:     "",
			DownloadMode:   "all",
		}); !errors.Is(err, ErrActiveJobExists) {
			t.Fatalf("expected active explicit all-mode job to block discovery job, got %v", err)
		}

		// Active best-mode job (or empty-key discovery job) blocks explicit all-mode jobs on another item.
		if _, err := db.CreateJob(ctx, JobRecord{
			ID:             "job-best-active",
			JellyfinItemID: "mv-best",
			ItemName:       "Arrival",
			ItemType:       "Movie",
			TrailerKey:     "youtube:tFMo3UJ4B4g",
			DownloadMode:   "best",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.CreateJob(ctx, JobRecord{
			ID:             "job-all-blocked-by-best",
			JellyfinItemID: "mv-best",
			ItemName:       "Arrival",
			ItemType:       "Movie",
			TrailerKey:     "vimeo:999999",
			DownloadMode:   "all",
		}); !errors.Is(err, ErrActiveJobExists) {
			t.Fatalf("expected active best-mode job to block all-mode job, got %v", err)
		}
		if _, err := db.CreateJob(ctx, JobRecord{
			ID:             "job-disc-active",
			JellyfinItemID: "mv-disc",
			ItemName:       "Blade Runner",
			ItemType:       "Movie",
			TrailerKey:     "",
			DownloadMode:   "all",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.CreateJob(ctx, JobRecord{
			ID:             "job-all-blocked-by-disc",
			JellyfinItemID: "mv-disc",
			ItemName:       "Blade Runner",
			ItemType:       "Movie",
			TrailerKey:     "youtube:gCcx85zbxz4",
			DownloadMode:   "all",
		}); !errors.Is(err, ErrActiveJobExists) {
			t.Fatalf("expected active discovery job to block explicit all-mode job, got %v", err)
		}

		activeList, err := db.GetActiveJobsForItem(ctx, "mv-1")
		if err != nil || len(activeList) != 2 {
			t.Fatalf("expected 2 active jobs, got %+v err=%v", activeList, err)
		}

		if err := db.UpsertDownloadedTrailer(ctx, DownloadedTrailerRecord{
			JellyfinItemID: "mv-1",
			TrailerKey:     "youtube:8g18jFHCLXk",
			Provider:       "youtube",
			VideoID:        "8g18jFHCLXk",
			YouTubeVideoID: "8g18jFHCLXk",
			CandidateURL:   "https://www.youtube.com/watch?v=8g18jFHCLXk",
			TrailerName:    "Official Trailer",
			FinalMediaPath: "/data/Movies/Dune/trailers/Official Trailer [youtube-8g18jFHCLXk].mp4",
			DownloadedAt:   now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertDownloadedTrailer(ctx, DownloadedTrailerRecord{
			JellyfinItemID: "mv-1",
			TrailerKey:     "vimeo:1084537",
			Provider:       "vimeo",
			VideoID:        "1084537",
			CandidateURL:   "https://vimeo.com/1084537",
			TrailerName:    "Teaser Trailer",
			FinalMediaPath: "/data/Movies/Dune/trailers/Teaser Trailer [vimeo-1084537].mp4",
			DownloadedAt:   now.Add(time.Minute),
		}); err != nil {
			t.Fatal(err)
		}

		list, err := db.ListDownloadedTrailers(ctx, "mv-1")
		if err != nil || len(list) != 2 {
			t.Fatalf("expected 2 downloaded trailers, got %+v err=%v", list, err)
		}
		latest, err := db.GetDownloadedTrailer(ctx, "mv-1")
		if err != nil || latest.TrailerKey != "vimeo:1084537" {
			t.Fatalf("expected GetDownloadedTrailer to return newest trailer, got %+v err=%v", latest, err)
		}

		if err := db.DeleteDownloadedTrailer(ctx, "mv-1", "youtube:8g18jFHCLXk"); err != nil {
			t.Fatal(err)
		}
		listAfterDel, err := db.ListDownloadedTrailers(ctx, "mv-1")
		if err != nil || len(listAfterDel) != 1 || listAfterDel[0].TrailerKey != "vimeo:1084537" {
			t.Fatalf("expected 1 trailer remaining after delete, got %+v err=%v", listAfterDel, err)
		}

		// Overwriting the same final_media_path with a different trailer_key replaces the ghost row.
		if err := db.UpsertDownloadedTrailer(ctx, DownloadedTrailerRecord{
			JellyfinItemID: "mv-1",
			TrailerKey:     "youtube:REPLACEMENT1",
			Provider:       "youtube",
			VideoID:        "REPLACEMENT1",
			YouTubeVideoID: "REPLACEMENT1",
			CandidateURL:   "https://www.youtube.com/watch?v=REPLACEMENT1",
			FinalMediaPath: "/data/Movies/Dune/trailers/Teaser Trailer [vimeo-1084537].mp4",
			DownloadedAt:   now.Add(2 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		listAfterOverwrite, err := db.ListDownloadedTrailers(ctx, "mv-1")
		if err != nil || len(listAfterOverwrite) != 1 || listAfterOverwrite[0].TrailerKey != "youtube:REPLACEMENT1" {
			t.Fatalf("expected overwritten path to delete stale trailer_key row, got %+v err=%v", listAfterOverwrite, err)
		}
		if err := db.DeleteDownloadedTrailersByPath(ctx, "mv-1", "/data/Movies/Dune/trailers/Teaser Trailer [vimeo-1084537].mp4"); err != nil {
			t.Fatal(err)
		}
		if listAfterPathDel, err := db.ListDownloadedTrailers(ctx, "mv-1"); err != nil || len(listAfterPathDel) != 0 {
			t.Fatalf("expected DeleteDownloadedTrailersByPath to remove row, got %+v err=%v", listAfterPathDel, err)
		}

		// UpdateDownloadedTrailerPath updates matching rows for the target item and leaves others untouched.
		if err := db.UpsertDownloadedTrailer(ctx, DownloadedTrailerRecord{
			JellyfinItemID: "mv-1",
			TrailerKey:     "youtube:8g18jFHCLXk",
			CandidateURL:   "https://www.youtube.com/watch?v=8g18jFHCLXk",
			FinalMediaPath: "/data/Movies/Dune/Dune-trailer.mp4",
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertDownloadedTrailer(ctx, DownloadedTrailerRecord{
			JellyfinItemID: "mv-2",
			TrailerKey:     "youtube:8g18jFHCLXk",
			CandidateURL:   "https://www.youtube.com/watch?v=8g18jFHCLXk",
			FinalMediaPath: "/data/Movies/Dune/Dune-trailer.mp4",
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.UpdateDownloadedTrailerPath(ctx, "mv-1", "/data/Movies/Dune/Dune-trailer.mp4", "/data/Movies/Dune/trailers/Dune-trailer.mp4"); err != nil {
			t.Fatal(err)
		}
		got1, err := db.GetDownloadedTrailer(ctx, "mv-1")
		if err != nil || got1.FinalMediaPath != "/data/Movies/Dune/trailers/Dune-trailer.mp4" {
			t.Fatalf("expected mv-1 path updated, got %+v err=%v", got1, err)
		}
		got2, err := db.GetDownloadedTrailer(ctx, "mv-2")
		if err != nil || got2.FinalMediaPath != "/data/Movies/Dune/Dune-trailer.mp4" {
			t.Fatalf("expected mv-2 path untouched, got %+v err=%v", got2, err)
		}
	})

	t.Run("upgrades v4 database preserving existing downloaded trailers and jobs", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "v4-upgrade.db")
		raw, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.ExecContext(ctx, `
CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL);
`); err != nil {
			t.Fatal(err)
		}
		for _, m := range migrations {
			if m.version >= 5 {
				continue
			}
			if _, err := raw.ExecContext(ctx, m.sql); err != nil {
				t.Fatalf("seed v%d failed: %v", m.version, err)
			}
			if _, err := raw.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`, m.version, m.name, formatTime(time.Now().UTC())); err != nil {
				t.Fatal(err)
			}
		}
		nowStr := formatTime(time.Now().UTC())
		if _, err := raw.ExecContext(ctx, `
INSERT INTO downloaded_trailers (jellyfin_item_id, youtube_video_id, candidate_url, final_media_path, language, width, height, duration_seconds, video_codec, audio_codec, size_bytes, downloaded_at)
VALUES
  ('mv-yt', '8g18jFHCLXk', 'https://www.youtube.com/watch?v=8g18jFHCLXk', '/data/Movies/Dune/trailers/Official Trailer.mp4', 'en', 1920, 1080, 184.0, 'h264', 'aac', 1000, ?),
  ('mv-vimeo', '', 'https://vimeo.com/1084537', '/data/Movies/VimeoMovie/trailers/Official Trailer.mp4', 'en', 1920, 1080, 120.0, 'h264', 'aac', 900, ?),
  ('mv-url', '', 'https://download.blender.org/durian/trailer/sintel_trailer-720p.mp4', '/data/Movies/Sintel/trailers/Official Trailer.mp4', 'en', 1280, 720, 52.0, 'h264', 'aac', 500, ?);
INSERT INTO jobs (id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, state, next_attempt_at, created_at, updated_at)
VALUES
  ('job-legacy', 'mv-yt', 'Dune', 'Movie', '', '', 'completed', ?, ?, ?),
  ('job-active', 'mv-vimeo', 'VimeoMovie', 'Movie', 'https://vimeo.com/1084537', '', 'downloading', ?, ?, ?);
`, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr); err != nil {
			t.Fatal(err)
		}
		_ = raw.Close()

		upgraded, err := Open(ctx, dbPath)
		if err != nil {
			t.Fatalf("Open(v4) upgrade to v5 failed: %v", err)
		}
		defer upgraded.Close()

		gotYT, err := upgraded.GetDownloadedTrailer(ctx, "mv-yt")
		if err != nil || gotYT.TrailerKey != "youtube:8g18jFHCLXk" || gotYT.Provider != "youtube" || gotYT.VideoID != "8g18jFHCLXk" {
			t.Fatalf("unexpected migrated YouTube trailer: %+v err=%v", gotYT, err)
		}
		gotVimeo, err := upgraded.GetDownloadedTrailer(ctx, "mv-vimeo")
		if err != nil || gotVimeo.TrailerKey != "url:https://vimeo.com/1084537" || gotVimeo.Provider != "url" {
			t.Fatalf("unexpected migrated Vimeo trailer: %+v err=%v", gotVimeo, err)
		}
		gotURL, err := upgraded.GetDownloadedTrailer(ctx, "mv-url")
		if err != nil || gotURL.TrailerKey != "url:https://download.blender.org/durian/trailer/sintel_trailer-720p.mp4" || gotURL.Provider != "url" {
			t.Fatalf("unexpected migrated generic URL trailer: %+v err=%v", gotURL, err)
		}
		gotJob, err := upgraded.GetJob(ctx, "job-legacy")
		if err != nil || gotJob.DownloadMode != "best" || gotJob.TrailerKey != "" {
			t.Fatalf("unexpected migrated job: %+v err=%v", gotJob, err)
		}
		recovered, err := upgraded.RecoverInterruptedJobs(ctx)
		if err != nil || len(recovered) != 1 || recovered[0].ID != "job-active" || recovered[0].DownloadMode != "best" {
			t.Fatalf("expected active v4 job recovered cleanly after v5 upgrade, got %+v err=%v", recovered, err)
		}
	})
}

func TestClaimNextReadyNonYouTubeJobAndDeferredRequeue(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "non-yt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	seed := []JobRecord{
		{
			ID:             "job-yt-watch",
			JellyfinItemID: "mv-1",
			ItemName:       "YT Watch",
			ItemType:       "Movie",
			Priority:       100,
			CandidateURL:   "https://www.youtube.com/watch?v=8g18jFHCLXk",
			YouTubeVideoID: "8g18jFHCLXk",
			TrailerKey:     "youtube:8g18jFHCLXk",
			DownloadMode:   "all",
			NextAttemptAt:  now,
		},
		{
			ID:             "job-discovery",
			JellyfinItemID: "mv-2",
			ItemName:       "Discovery",
			ItemType:       "Movie",
			Priority:       100,
			CandidateURL:   "",
			DownloadMode:   "best",
			NextAttemptAt:  now,
		},
		{
			ID:             "job-youtu-be",
			JellyfinItemID: "mv-3",
			ItemName:       "YT Short",
			ItemType:       "Movie",
			Priority:       100,
			CandidateURL:   "https://youtu.be/dQw4w9WgXcQ",
			TrailerKey:     "url:short",
			DownloadMode:   "all",
			NextAttemptAt:  now,
		},
		{
			ID:             "job-vimeo",
			JellyfinItemID: "mv-4",
			ItemName:       "Vimeo Movie",
			ItemType:       "Movie",
			Priority:       0,
			CandidateURL:   "https://vimeo.com/1084537",
			TrailerKey:     "vimeo:1084537",
			DownloadMode:   "all",
			NextAttemptAt:  now,
		},
	}
	for _, j := range seed {
		if _, err := db.CreateJob(ctx, j); err != nil {
			t.Fatalf("CreateJob(%s) failed: %v", j.ID, err)
		}
	}

	claimed, err := db.ClaimNextReadyNonYouTubeJob(ctx, now.Add(time.Second))
	if err != nil {
		t.Fatalf("ClaimNextReadyNonYouTubeJob failed: %v", err)
	}
	if claimed.ID != "job-vimeo" {
		t.Fatalf("expected job-vimeo claimed first, got %s", claimed.ID)
	}

	if _, err := db.ClaimNextReadyNonYouTubeJob(ctx, now.Add(time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when only YT/discovery jobs remain, got %v", err)
	}

	// Claim a YT job, verify attempt_count increments to 1, then deferred-requeue restores it to 0.
	ytClaimed, err := db.ClaimNextReadyJob(ctx, now.Add(time.Second))
	if err != nil {
		t.Fatalf("ClaimNextReadyJob failed: %v", err)
	}
	if ytClaimed.AttemptCount != 1 {
		t.Fatalf("expected AttemptCount=1 after claim, got %d", ytClaimed.AttemptCount)
	}

	deferUntil := now.Add(15 * time.Minute)
	if err := db.RequeueJobDeferred(ctx, ytClaimed.ID, deferUntil, "bot check", "bot_blocked"); err != nil {
		t.Fatalf("RequeueJobDeferred failed: %v", err)
	}
	reloaded, err := db.GetJob(ctx, ytClaimed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State != JobStateQueued || reloaded.AttemptCount != 0 || reloaded.LastErrorClass != "bot_blocked" || reloaded.LastError != "bot check" {
		t.Fatalf("unexpected deferred job state: %+v", reloaded)
	}

	// Cancelled jobs must stay cancelled on RequeueJobDeferred.
	if _, err := db.CancelJob(ctx, reloaded.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.RequeueJobDeferred(ctx, reloaded.ID, deferUntil, "late error", "bot_blocked"); err != nil {
		t.Fatal(err)
	}
	cancelled, err := db.GetJob(ctx, reloaded.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.State != JobStateCancelled {
		t.Fatalf("expected cancelled job to remain cancelled, got %s", cancelled.State)
	}
}

func TestListActivePermanentFailures(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "perm-failures.db"))
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	insertJob := func(id, itemID, trailerKey, state, errMsg, errClass, completedAt string) {
		t.Helper()
		const q = `
INSERT INTO jobs (
	id, jellyfin_item_id, item_name, item_type, trailer_key, download_mode,
	state, next_attempt_at, last_error, last_error_class, source,
	created_at, completed_at, updated_at
) VALUES (?, ?, 'Movie', 'Movie', ?, 'all', ?, ?, ?, ?, 'test', ?, ?, ?);`
		if _, err := db.sql.ExecContext(ctx, q,
			id, itemID, trailerKey, state, completedAt, errMsg, errClass, completedAt, completedAt, completedAt,
		); err != nil {
			t.Fatalf("insertJob(%s) failed: %v", id, err)
		}
	}

	// 1. Active permanent failure (with a later cancelled job that must NOT clear it).
	insertJob("j-active-perm", "item-1", "youtube:AAA", "failed", "Private video", "permanent", "2026-12-31T10:00:00Z")
	insertJob("j-active-cancel", "item-1", "youtube:AAA", "cancelled", "", "", "2026-12-31T11:00:00Z")

	// 2. Sibling trailer key on the same item cleared by a newer completed job.
	insertJob("j-cleared-old", "item-1", "youtube:BBB", "failed", "Video unavailable", "permanent", "2026-12-31T10:00:00Z")
	insertJob("j-cleared-done", "item-1", "youtube:BBB", "completed", "", "", "2026-12-31T10:05:00Z")

	// 3. Discovery trailer key ("") on the same item cleared by a newer transient failure
	//    using a fractional-second timestamp after a whole-second RFC3339 timestamp.
	insertJob("j-ts-perm", "item-1", "", "failed", "no suitable trailer candidate found", "permanent", "2026-12-31T12:00:00Z")
	insertJob("j-ts-trans", "item-1", "", "failed", "timeout", "transient", "2026-12-31T12:00:00.5Z")

	// 4. Separate item where fractional-second permanent failure is newer than whole-second completed job.
	insertJob("j-ts-done-3", "item-3", "youtube:DDD", "completed", "", "", "2026-12-31T12:00:00Z")
	insertJob("j-ts-perm-3", "item-3", "youtube:DDD", "failed", "Sign in to confirm your age", "permanent", "2026-12-31T12:00:00.5Z")

	// 5. Independent discovery permanent failure.
	insertJob("j-disc-perm", "item-4", "", "failed", "no suitable trailer candidate found", "permanent", "2026-12-31T09:00:00Z")

	rows, err := db.ListActivePermanentFailures(ctx)
	if err != nil {
		t.Fatalf("ListActivePermanentFailures failed: %v", err)
	}
	type key struct{ itemID, trailerKey string }
	got := make(map[key]PermanentFailureRecord, len(rows))
	for _, r := range rows {
		got[key{itemID: r.JellyfinItemID, trailerKey: r.TrailerKey}] = r
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 active permanent failures, got %+v", rows)
	}

	want1 := got[key{"item-1", "youtube:AAA"}]
	wantTS1, _ := parseTime("2026-12-31T10:00:00Z")
	if want1.LastError != "Private video" || !want1.FailedAt.Equal(wantTS1) {
		t.Fatalf("unexpected item-1 youtube:AAA record: %+v", want1)
	}

	want3 := got[key{"item-3", "youtube:DDD"}]
	wantTS3, _ := parseTime("2026-12-31T12:00:00.5Z")
	if want3.LastError != "Sign in to confirm your age" || !want3.FailedAt.Equal(wantTS3) {
		t.Fatalf("unexpected item-3 youtube:DDD record: %+v", want3)
	}

	want4 := got[key{"item-4", ""}]
	wantTS4, _ := parseTime("2026-12-31T09:00:00Z")
	if want4.LastError != "no suitable trailer candidate found" || !want4.FailedAt.Equal(wantTS4) {
		t.Fatalf("unexpected item-4 discovery record: %+v", want4)
	}
}
