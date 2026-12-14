package scanner

import (
	"context"
	"errors"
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

	// Dry-run limit caps PlannedCount as well.
	drySum, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: true, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if drySum.PlannedCount != 1 || drySum.MovedCount != 0 {
		t.Fatalf("expected dry-run limit=1 to plan 1 trailer, got %+v", drySum)
	}
}

func TestMigrateTrailersEllipsesSidecarDedupeAndErrors(t *testing.T) {
	mediaRoot, _, cfg, db := newMigrateTestSetup(t, false)
	ctx := context.Background()
	outsideDir := t.TempDir()

	// 1. Filename with ellipses ("...") migrates cleanly.
	hollyDir := filepath.Join(mediaRoot, "Movies", "Once Upon a Time... in Hollywood (2019)")
	if err := os.MkdirAll(hollyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hollyMovie := filepath.Join(hollyDir, "Once Upon a Time... in Hollywood (2019).mkv")
	hollyTrailer := filepath.Join(hollyDir, "Once Upon a Time... in Hollywood (2019)-trailer.mp4")
	hollySub := filepath.Join(hollyDir, "Once Upon a Time... in Hollywood (2019)-trailer.en.srt")
	for _, f := range []string{hollyMovie, hollyTrailer, hollySub} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 2. Two inline trailers sharing the same stem + shorter/longer dot-prefix stems.
	multiStemDir := filepath.Join(mediaRoot, "Movies", "MultiStem (2024)")
	if err := os.MkdirAll(multiStemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	msMovie := filepath.Join(multiStemDir, "MultiStem (2024).mkv")
	msTrailerMKV := filepath.Join(multiStemDir, "MultiStem (2024)-trailer.mkv")
	msTrailerMP4 := filepath.Join(multiStemDir, "MultiStem (2024)-trailer.mp4")
	msSharedSub := filepath.Join(multiStemDir, "MultiStem (2024)-trailer.en.srt")
	msShortTrailer := filepath.Join(multiStemDir, "trailer.mp4")
	msShortSub := filepath.Join(multiStemDir, "trailer.en.srt")
	msLongTrailer := filepath.Join(multiStemDir, "trailer.teaser-trailer.mp4")
	msLongSub := filepath.Join(multiStemDir, "trailer.teaser-trailer.en.srt")
	for _, f := range []string{msMovie, msTrailerMKV, msTrailerMP4, msSharedSub, msShortTrailer, msShortSub, msLongTrailer, msLongSub} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 3. Sidecar conflict + symlinked sidecar do not block moving the trailer itself.
	scGuardDir := filepath.Join(mediaRoot, "Movies", "SidecarGuard (2024)")
	if err := os.MkdirAll(filepath.Join(scGuardDir, "trailers"), 0o755); err != nil {
		t.Fatal(err)
	}
	scMovie := filepath.Join(scGuardDir, "SidecarGuard (2024).mkv")
	scTrailer := filepath.Join(scGuardDir, "SidecarGuard (2024)-trailer.mp4")
	scConflictSrc := filepath.Join(scGuardDir, "SidecarGuard (2024)-trailer.en.srt")
	scConflictDst := filepath.Join(scGuardDir, "trailers", "SidecarGuard (2024)-trailer.en.srt")
	outsideImg := filepath.Join(outsideDir, "outside.jpg")
	for _, f := range []string{scMovie, scTrailer, scConflictSrc, scConflictDst, outsideImg} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outsideImg, filepath.Join(scGuardDir, "SidecarGuard (2024)-trailer-poster.jpg")); err != nil {
		t.Fatal(err)
	}

	jf := &migrateStubJF{
		items: []jellyfin.MediaItem{
			{Id: "holly-1", Name: "Once Upon a Time... in Hollywood", Type: "Movie", ProductionYear: 2019, Path: hollyMovie},
			{Id: "ms-1", Name: "MultiStem", Type: "Movie", ProductionYear: 2024, Path: msMovie},
			{Id: "scg-1", Name: "SidecarGuard", Type: "Movie", ProductionYear: 2024, Path: scMovie},
		},
	}
	sc := New(cfg, db, jf, nil, cfg.NewRedactor(), nil)

	// Dry-run on MultiStem must not double-count shared sidecar across .mkv and .mp4.
	dryMS, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: true, ItemIDs: []string{"ms-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if dryMS.FilesFound != 4 || dryMS.PlannedCount != 4 || dryMS.SidecarsPlannedCount != 3 {
		t.Fatalf("expected 4 trailers and 3 unique sidecars planned, got %+v", dryMS)
	}
	sidecarPlans := 0
	for _, entry := range dryMS.Entries {
		for _, scEntry := range entry.Sidecars {
			if scEntry.Status == "planned" {
				sidecarPlans++
			}
		}
	}
	if sidecarPlans != 3 {
		t.Fatalf("expected 3 planned sidecars across entries, got %d (%+v)", sidecarPlans, dryMS.Entries)
	}

	// Simulate RefreshItem error on full apply; moves must still succeed and report refresh_failed_count.
	jf.refErr = errors.New("refresh failed")
	applySum, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false})
	if err != nil {
		t.Fatal(err)
	}
	if applySum.MovedCount != 6 || applySum.SidecarsMovedCount != 4 || applySum.RefreshFailedCount != 3 || applySum.RefreshedCount != 0 {
		t.Fatalf("unexpected apply summary: %+v", applySum)
	}

	// Verify conflicting/symlinked sidecars stayed in root while trailer moved.
	if _, err := os.Stat(scConflictSrc); err != nil {
		t.Fatalf("conflicting sidecar should remain in root: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(scGuardDir, "SidecarGuard (2024)-trailer-poster.jpg")); err != nil {
		t.Fatalf("symlinked sidecar should remain in root: %v", err)
	}
	var scGuardEntry MigrateEntry
	for _, e := range applySum.Entries {
		if e.ItemID == "scg-1" {
			scGuardEntry = e
		}
	}
	if scGuardEntry.Status != "moved" || len(scGuardEntry.Sidecars) != 2 {
		t.Fatalf("expected moved SidecarGuard entry with 2 skipped sidecars, got %+v", scGuardEntry)
	}
	statuses := map[string]string{}
	for _, scEntry := range scGuardEntry.Sidecars {
		statuses[filepath.Base(scEntry.SourcePath)] = scEntry.Status
	}
	if statuses["SidecarGuard (2024)-trailer.en.srt"] != "skipped_conflict" ||
		statuses["SidecarGuard (2024)-trailer-poster.jpg"] != "skipped_symlink" {
		t.Fatalf("unexpected sidecar statuses: %+v", statuses)
	}
}

func TestMigrateTrailersTargetedIDsAndSharedDirHardening(t *testing.T) {
	mediaRoot, _, cfg, db := newMigrateTestSetup(t, false)
	ctx := context.Background()

	// 1. Multi-version movie: targeting one version updates/refreshes both, and active job on sibling skips.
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

	// 2. Series + Season sharing path (SeasonTrailers=false): targeting Season must skip as ineligible without marking Series shared.
	showDir := filepath.Join(mediaRoot, "Shows", "Fleabag (2016)")
	if err := os.MkdirAll(showDir, 0o755); err != nil {
		t.Fatal(err)
	}
	showTrailer := filepath.Join(showDir, "trailer.mp4")
	if err := os.WriteFile(showTrailer, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Pairwise shared-dir detection when items[0] lacks provider IDs and items[1]/[2] have conflicting TMDb IDs.
	ambigDir := filepath.Join(mediaRoot, "Movies", "Ambiguous (2020)")
	if err := os.MkdirAll(ambigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ambig1 := filepath.Join(ambigDir, "Ambiguous (2020) - A.mkv")
	ambig2 := filepath.Join(ambigDir, "Ambiguous (2020) - B.mkv")
	ambig3 := filepath.Join(ambigDir, "Ambiguous (2020) - C.mkv")
	ambigTrailer := filepath.Join(ambigDir, "Ambiguous (2020)-trailer.mp4")
	for _, f := range []string{ambig1, ambig2, ambig3, ambigTrailer} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sNum := 1
	jf := &migrateStubJF{
		items: []jellyfin.MediaItem{
			{Id: "dune-1080", Name: "Dune", Type: "Movie", ProductionYear: 2021, Path: dune1080, ProviderIds: map[string]string{"Tmdb": "438631"}},
			{Id: "dune-4k", Name: "Dune", Type: "Movie", ProductionYear: 2021, Path: dune4k, ProviderIds: map[string]string{"Tmdb": "438631"}},
			{Id: "show-1", Name: "Fleabag", Type: "Series", ProductionYear: 2016, Path: showDir},
			{Id: "season-1", Name: "Season 1", Type: "Season", SeriesId: "show-1", IndexNumber: &sNum, Path: showDir},
			{Id: "ambig-1", Name: "Ambiguous", Type: "Movie", ProductionYear: 2020, Path: ambig1},
			{Id: "ambig-2", Name: "Ambiguous", Type: "Movie", ProductionYear: 2020, Path: ambig2, ProviderIds: map[string]string{"Tmdb": "111"}},
			{Id: "ambig-3", Name: "Ambiguous", Type: "Movie", ProductionYear: 2020, Path: ambig3, ProviderIds: map[string]string{"Tmdb": "222"}},
		},
	}
	sc := New(cfg, db, jf, nil, cfg.NewRedactor(), nil)

	// Active job on sibling dune-4k blocks migrating targeted dune-1080.
	if _, err := db.CreateJob(ctx, database.JobRecord{
		ID:             "sibling-active",
		JellyfinItemID: "dune-4k",
		ItemName:       "Dune",
		ItemType:       "Movie",
		State:          database.JobStateDownloading,
	}); err != nil {
		t.Fatal(err)
	}
	sibBlocked, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, ItemIDs: []string{"dune-1080"}})
	if err != nil {
		t.Fatal(err)
	}
	if sibBlocked.SkippedActiveJob != 1 || sibBlocked.MovedCount != 0 {
		t.Fatalf("expected active job on sibling to skip targeted move, got %+v", sibBlocked)
	}

	// Cancel job, then targeted migration of dune-1080 moves once and refreshes both dune-1080 and dune-4k.
	if _, err := db.CancelJob(ctx, "sibling-active"); err != nil {
		t.Fatal(err)
	}
	sibMoved, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, ItemIDs: []string{"dune-1080"}})
	if err != nil {
		t.Fatal(err)
	}
	if sibMoved.MovedCount != 1 || !reflect.DeepEqual(jf.RefreshedIDs(), []string{"dune-1080", "dune-4k"}) {
		t.Fatalf("expected 1 move and both versions refreshed, got sum=%+v refreshed=%v", sibMoved, jf.RefreshedIDs())
	}

	// Targeting Season when SeasonTrailers=false skips as ineligible without causing Series shared_dir.
	seasonSkip, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, ItemIDs: []string{"season-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if seasonSkip.TotalItems != 1 || seasonSkip.SkippedInvalidPath != 1 || seasonSkip.MovedCount != 0 {
		t.Fatalf("expected ineligible season skipped, got %+v", seasonSkip)
	}

	// Ambiguous folder with conflicting TMDb IDs on items[1] and items[2] skips as shared_dir.
	ambigSkip, err := sc.MigrateTrailers(ctx, MigrateOptions{DryRun: false, ItemIDs: []string{"ambig-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if ambigSkip.SkippedSharedDir != 1 || ambigSkip.MovedCount != 0 {
		t.Fatalf("expected pairwise shared_dir detection, got %+v", ambigSkip)
	}

	// Two Seasons without SeriesId / SeriesProviderIds but different SeriesName are distinct.
	if !isSharedDistinctDir([]jellyfin.MediaItem{
		{Id: "s1", Name: "Season 1", Type: "Season", SeriesName: "Show A", IndexNumber: &sNum},
		{Id: "s2", Name: "Season 1", Type: "Season", SeriesName: "Show B", IndexNumber: &sNum},
	}) {
		t.Fatal("expected Seasons with different SeriesName and empty SeriesId to be distinct")
	}

	// mergeMovedLocalTrailers preserves existing trailers and updates moved paths without wiping to [].
	if err := db.UpsertItem(ctx, database.ItemRecord{
		JellyfinID:      "merge-1",
		Name:            "Merge",
		Type:            "Movie",
		Path:            "/data/Movies/Merge/Merge.mkv",
		MediaDir:        "/data/Movies/Merge",
		HasLocalTrailer: true,
		LocalTrailers:   []string{"/data/Movies/Merge/Merge-trailer.mp4", "/data/Movies/Merge/trailers/Existing.mp4"},
	}); err != nil {
		t.Fatal(err)
	}
	merged, ok := mergeMovedLocalTrailers(ctx, db, "merge-1", [][2]string{
		{"/data/Movies/Merge/Merge-trailer.mp4", "/data/Movies/Merge/trailers/Merge-trailer.mp4"},
	})
	wantMerged := []string{"/data/Movies/Merge/trailers/Existing.mp4", "/data/Movies/Merge/trailers/Merge-trailer.mp4"}
	if !ok || !reflect.DeepEqual(merged, wantMerged) {
		t.Fatalf("unexpected mergeMovedLocalTrailers result: ok=%v got=%v want=%v", ok, merged, wantMerged)
	}
}
