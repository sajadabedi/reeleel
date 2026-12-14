package scanner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
)

type migrateStubJF struct {
	items     []jellyfin.MediaItem
	listErr   error
	getErr    error
	refErr    error
	mu        sync.Mutex
	refreshed []string
}

func (s *migrateStubJF) ListMediaItems(_ context.Context) ([]jellyfin.MediaItem, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.items, nil
}

func (s *migrateStubJF) GetItem(_ context.Context, itemID string) (*jellyfin.MediaItem, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	for _, it := range s.items {
		if it.Id == itemID {
			cp := it
			return &cp, nil
		}
	}
	return nil, jellyfin.ErrNotFound
}

func (s *migrateStubJF) RefreshItem(_ context.Context, itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refreshed = append(s.refreshed, itemID)
	return s.refErr
}

func (s *migrateStubJF) RefreshedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.refreshed))
	copy(out, s.refreshed)
	return out
}

func newMigrateTestSetup(t *testing.T, seasonTrailers bool) (string, string, config.Config, *database.DB) {
	t.Helper()
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	for _, d := range []string{mediaRoot, configDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		JellyfinURL:     "http://localhost:8096",
		JellyfinAPIKey:  "jf-key",
		MediaPath:       mediaRoot,
		ConfigPath:      configDir,
		ListenAddr:      ":7890",
		Concurrency:     1,
		MaxHeight:       1080,
		TrailerDirName:  "trailers",
		TrailerFilename: "Official Trailer.mp4",
		SeasonTrailers:  seasonTrailers,
		TZ:              "UTC",
	}
	db, err := database.Open(context.Background(), cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return mediaRoot, configDir, cfg, db
}

func TestMigrateTrailersDryRunAndApplyWithSidecars(t *testing.T) {
	mediaRoot, _, cfg, db := newMigrateTestSetup(t, false)
	ctx := context.Background()

	movieDir := filepath.Join(mediaRoot, "Movies", "Alien (1979)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	movieFile := filepath.Join(movieDir, "Alien (1979).mkv")
	mainSub := filepath.Join(movieDir, "Alien (1979).en.srt")
	inlineTrailer := filepath.Join(movieDir, "Alien (1979)-trailer.mkv")
	trailerSub := filepath.Join(movieDir, "Alien (1979)-trailer.en.srt")
	trailerNFO := filepath.Join(movieDir, "Alien (1979)-trailer.nfo")
	trailerThumb := filepath.Join(movieDir, "Alien (1979)-trailer-thumb.jpg")
	for _, f := range []string{movieFile, mainSub, inlineTrailer, trailerSub, trailerNFO, trailerThumb} {
		if err := os.WriteFile(f, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	resolvedMovieDir, _ := filepath.EvalSymlinks(movieDir)
	if err := db.UpsertItem(ctx, database.ItemRecord{
		JellyfinID:      "alien-1",
		Name:            "Alien",
		Type:            "Movie",
		ProductionYear:  1979,
		Path:            movieFile,
		MediaDir:        resolvedMovieDir,
		HasLocalTrailer: true,
		LocalTrailers:   []string{filepath.Join(resolvedMovieDir, "Alien (1979)-trailer.mkv")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertDownloadedTrailer(ctx, database.DownloadedTrailerRecord{
		JellyfinItemID: "alien-1",
		TrailerKey:     "path:inline",
		FinalMediaPath: filepath.Join(resolvedMovieDir, "Alien (1979)-trailer.mkv"),
	}); err != nil {
		t.Fatal(err)
	}

	jf := &migrateStubJF{
		items: []jellyfin.MediaItem{
			{
				Id:             "alien-1",
				Name:           "Alien",
				Type:           "Movie",
				ProductionYear: 1979,
				Path:           movieFile,
			},
		},
	}
	sc := New(cfg, db, jf, nil, cfg.NewRedactor(), nil)

	// 1. Dry-run plans moves without modifying disk, DB, or refreshing Jellyfin.
	drySum, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: true, Source: "test"})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if !drySum.DryRun || drySum.FilesFound != 1 || drySum.PlannedCount != 1 || drySum.MovedCount != 0 || drySum.SidecarsPlannedCount != 3 || drySum.SidecarsMovedCount != 0 {
		t.Fatalf("unexpected dry-run summary: %+v", drySum)
	}
	if len(jf.RefreshedIDs()) != 0 {
		t.Fatalf("dry-run must not refresh Jellyfin, got %v", jf.RefreshedIDs())
	}
	if _, err := os.Stat(inlineTrailer); err != nil {
		t.Fatalf("dry-run must not move trailer: %v", err)
	}

	// 2. Apply moves trailer + sidecars, leaves main movie + main subtitle untouched, updates DB & refreshes.
	applySum, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, Source: "test"})
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if applySum.DryRun || applySum.MovedCount != 1 || applySum.SidecarsMovedCount != 3 || applySum.RefreshedCount != 1 || applySum.RefreshFailedCount != 0 {
		t.Fatalf("unexpected apply summary: %+v", applySum)
	}

	for _, mustStay := range []string{movieFile, mainSub} {
		if _, err := os.Stat(mustStay); err != nil {
			t.Fatalf("main media file %q should remain in place: %v", mustStay, err)
		}
	}
	for _, mustGone := range []string{inlineTrailer, trailerSub, trailerNFO, trailerThumb} {
		if _, err := os.Stat(mustGone); !os.IsNotExist(err) {
			t.Fatalf("inline file %q should have moved, err=%v", mustGone, err)
		}
	}
	wantDest := filepath.Join(resolvedMovieDir, "trailers", "Alien (1979)-trailer.mkv")
	for _, mustExist := range []string{
		wantDest,
		filepath.Join(resolvedMovieDir, "trailers", "Alien (1979)-trailer.en.srt"),
		filepath.Join(resolvedMovieDir, "trailers", "Alien (1979)-trailer.nfo"),
		filepath.Join(resolvedMovieDir, "trailers", "Alien (1979)-trailer-thumb.jpg"),
	} {
		if _, err := os.Stat(mustExist); err != nil {
			t.Fatalf("expected migrated file %q: %v", mustExist, err)
		}
	}

	dbItem, err := db.GetItem(ctx, "alien-1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dbItem.LocalTrailers, []string{wantDest}) {
		t.Fatalf("expected DB local_trailers updated to [%q], got %v", wantDest, dbItem.LocalTrailers)
	}
	dlRec, err := db.GetDownloadedTrailer(ctx, "alien-1")
	if err != nil || dlRec.FinalMediaPath != wantDest {
		t.Fatalf("expected downloaded_trailers path updated to %q, got %+v err=%v", wantDest, dlRec, err)
	}
	if !reflect.DeepEqual(jf.RefreshedIDs(), []string{"alien-1"}) {
		t.Fatalf("expected RefreshItem called for alien-1, got %v", jf.RefreshedIDs())
	}

	// 3. Second run finds nothing to move.
	againSum, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if againSum.FilesFound != 0 || againSum.MovedCount != 0 {
		t.Fatalf("expected idempotent second run, got %+v", againSum)
	}
}

func TestMigrateTrailersSafetyGuardsAndMultiVersion(t *testing.T) {
	mediaRoot, _, cfg, db := newMigrateTestSetup(t, true)
	ctx := context.Background()
	outsideDir := t.TempDir()

	// A. Multi-version movie sharing one directory -> allowed, moved once, refreshes both items.
	duneDir := filepath.Join(mediaRoot, "Movies", "Dune (2021)")
	if err := os.MkdirAll(duneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dune1080 := filepath.Join(duneDir, "Dune (2021) - 1080p.mkv")
	dune4k := filepath.Join(duneDir, "Dune (2021) - 4K.mkv")
	duneTrailer := filepath.Join(duneDir, "Dune (2021)-trailer.mp4")
	for _, f := range []string{dune1080, dune4k, duneTrailer} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// B. Flat library shared by two distinct movies -> must skip!
	flatDir := filepath.Join(mediaRoot, "FlatMovies")
	if err := os.MkdirAll(flatDir, 0o755); err != nil {
		t.Fatal(err)
	}
	flatA := filepath.Join(flatDir, "Movie A (2020).mkv")
	flatB := filepath.Join(flatDir, "Movie B (2021).mkv")
	flatTrailer := filepath.Join(flatDir, "Movie A (2020)-trailer.mp4")
	for _, f := range []string{flatA, flatB, flatTrailer} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// C. Destination conflict -> must skip without overwriting!
	conflictDir := filepath.Join(mediaRoot, "Movies", "Heat (1995)")
	if err := os.MkdirAll(filepath.Join(conflictDir, "trailers"), 0o755); err != nil {
		t.Fatal(err)
	}
	heatFile := filepath.Join(conflictDir, "Heat (1995).mkv")
	heatInline := filepath.Join(conflictDir, "Heat (1995)-trailer.mp4")
	heatExisting := filepath.Join(conflictDir, "trailers", "Heat (1995)-trailer.mp4")
	if err := os.WriteFile(heatFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(heatInline, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(heatExisting, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}

	// D. Symlinked inline trailer -> must skip as skipped_symlink.
	symSrcDir := filepath.Join(mediaRoot, "Movies", "SymSrc (2022)")
	if err := os.MkdirAll(symSrcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "outside.mp4")
	if err := os.WriteFile(outsideFile, []byte("out"), 0o644); err != nil {
		t.Fatal(err)
	}
	symSrcFile := filepath.Join(symSrcDir, "SymSrc (2022).mkv")
	if err := os.WriteFile(symSrcFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(symSrcDir, "SymSrc (2022)-trailer.mp4")); err != nil {
		t.Fatal(err)
	}

	// E. Symlinked trailers directory -> must skip as skipped_symlink.
	symTargetDir := filepath.Join(mediaRoot, "Movies", "SymDest (2022)")
	if err := os.MkdirAll(symTargetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	symDestMovie := filepath.Join(symTargetDir, "SymDest (2022).mkv")
	symDestInline := filepath.Join(symTargetDir, "SymDest (2022)-trailer.mp4")
	for _, f := range []string{symDestMovie, symDestInline} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outsideDir, filepath.Join(symTargetDir, "trailers")); err != nil {
		t.Fatal(err)
	}

	// F. Active download job -> must skip as skipped_active_job.
	activeDir := filepath.Join(mediaRoot, "Movies", "Active (2023)")
	if err := os.MkdirAll(activeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	activeMovie := filepath.Join(activeDir, "Active (2023).mkv")
	activeTrailer := filepath.Join(activeDir, "Active (2023)-trailer.mp4")
	for _, f := range []string{activeMovie, activeTrailer} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CreateJob(ctx, database.JobRecord{
		ID:             "active-job-1",
		JellyfinItemID: "active-1",
		ItemName:       "Active",
		ItemType:       "Movie",
		State:          database.JobStateDownloading,
	}); err != nil {
		t.Fatal(err)
	}

	// G. Series and Season with existing capitalized "Trailers" folder.
	showDir := filepath.Join(mediaRoot, "Shows", "Severance (2022)")
	seasonDir := filepath.Join(showDir, "Season 01")
	if err := os.MkdirAll(filepath.Join(seasonDir, "Trailers"), 0o755); err != nil {
		t.Fatal(err)
	}
	showTrailer := filepath.Join(showDir, "trailer.mp4")
	seasonTrailer := filepath.Join(seasonDir, "Season 01-trailer.mkv")
	for _, f := range []string{showTrailer, seasonTrailer} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sNum := 1
	jf := &migrateStubJF{
		items: []jellyfin.MediaItem{
			{Id: "dune-1080", Name: "Dune", Type: "Movie", ProductionYear: 2021, Path: dune1080, ProviderIds: map[string]string{"Tmdb": "438631"}},
			{Id: "dune-4k", Name: "Dune", Type: "Movie", ProductionYear: 2021, Path: dune4k, ProviderIds: map[string]string{"Tmdb": "438631"}},
			{Id: "flat-a", Name: "Movie A", Type: "Movie", ProductionYear: 2020, Path: flatA, ProviderIds: map[string]string{"Tmdb": "101"}},
			{Id: "flat-b", Name: "Movie B", Type: "Movie", ProductionYear: 2021, Path: flatB, ProviderIds: map[string]string{"Tmdb": "102"}},
			{Id: "heat-1", Name: "Heat", Type: "Movie", ProductionYear: 1995, Path: heatFile},
			{Id: "symsrc-1", Name: "SymSrc", Type: "Movie", ProductionYear: 2022, Path: symSrcFile},
			{Id: "symdest-1", Name: "SymDest", Type: "Movie", ProductionYear: 2022, Path: symDestMovie},
			{Id: "active-1", Name: "Active", Type: "Movie", ProductionYear: 2023, Path: activeMovie},
			{Id: "sev-1", Name: "Severance", Type: "Series", ProductionYear: 2022, Path: showDir},
			{Id: "sev-s1", Name: "Season 1", Type: "Season", SeriesId: "sev-1", IndexNumber: &sNum, Path: seasonDir},
		},
	}

	sc := New(cfg, db, jf, nil, cfg.NewRedactor(), nil)

	// Targeted ItemIDs on flat-a must still detect flat-b in the same folder and skip!
	targetedFlat, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, ItemIDs: []string{"flat-a"}})
	if err != nil {
		t.Fatal(err)
	}
	if targetedFlat.SkippedSharedDir != 1 || targetedFlat.MovedCount != 0 {
		t.Fatalf("expected targeted flat-a to skip as shared dir, got %+v", targetedFlat)
	}

	// Full migration.
	sum, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if sum.MovedCount != 3 || sum.SkippedSharedDir != 1 || sum.SkippedConflict != 1 || sum.SkippedSymlink != 2 || sum.SkippedActiveJob != 1 || sum.RefreshedCount != 4 {
		t.Fatalf("unexpected migration counts: %+v", sum)
	}

	// Verify existing conflict file was NOT overwritten.
	rawConflict, err := os.ReadFile(heatExisting)
	if err != nil || string(rawConflict) != "keep-me" {
		t.Fatalf("expected existing trailer %q untouched, got %q err=%v", heatExisting, string(rawConflict), err)
	}
	// Verify Season trailer moved into existing capitalized "Trailers" folder without duplicate directory.
	resolvedSeasonDir, _ := filepath.EvalSymlinks(seasonDir)
	if _, err := os.Stat(filepath.Join(resolvedSeasonDir, "Trailers", "Season 01-trailer.mkv")); err != nil {
		t.Fatalf("expected season trailer moved into existing Trailers dir: %v", err)
	}
	seasonEntries, err := os.ReadDir(resolvedSeasonDir)
	if err != nil {
		t.Fatal(err)
	}
	var seasonDirs []string
	for _, e := range seasonEntries {
		if e.IsDir() {
			seasonDirs = append(seasonDirs, e.Name())
		}
	}
	if !reflect.DeepEqual(seasonDirs, []string{"Trailers"}) {
		t.Fatalf("expected only [Trailers] dir in seasonDir, got %v", seasonDirs)
	}
	// Verify both multi-version Dune items + Series + Season refreshed.
	gotRefreshed := jf.RefreshedIDs()
	wantRefreshed := []string{"dune-1080", "dune-4k", "sev-1", "sev-s1"}
	if !reflect.DeepEqual(gotRefreshed, wantRefreshed) {
		t.Fatalf("unexpected refreshed IDs: got %v want %v", gotRefreshed, wantRefreshed)
	}
}

func TestMigrateTrailersLimit(t *testing.T) {
	mediaRoot, _, cfg, db := newMigrateTestSetup(t, false)
	ctx := context.Background()

	dirA := filepath.Join(mediaRoot, "Movies", "Alpha (2020)")
	dirB := filepath.Join(mediaRoot, "Movies", "Beta (2021)")
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	movieA := filepath.Join(dirA, "Alpha (2020).mkv")
	trailerA := filepath.Join(dirA, "Alpha (2020)-trailer.mp4")
	movieB := filepath.Join(dirB, "Beta (2021).mkv")
	trailerB := filepath.Join(dirB, "Beta (2021)-trailer.mp4")
	for _, f := range []string{movieA, trailerA, movieB, trailerB} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	jf := &migrateStubJF{
		items: []jellyfin.MediaItem{
			{Id: "a", Name: "Alpha", Type: "Movie", ProductionYear: 2020, Path: movieA},
			{Id: "b", Name: "Beta", Type: "Movie", ProductionYear: 2021, Path: movieB},
		},
	}
	sc := New(cfg, db, jf, nil, cfg.NewRedactor(), nil)

	sum, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if sum.MovedCount != 1 || sum.FilesFound != 1 {
		t.Fatalf("expected limit=1 to move 1 trailer, got %+v", sum)
	}
	if _, err := os.Stat(trailerB); err != nil {
		t.Fatalf("expected second movie trailer untouched under limit=1: %v", err)
	}
}
