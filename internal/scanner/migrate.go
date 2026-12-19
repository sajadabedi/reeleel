package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/library"
)

type itemRefresher interface {
	RefreshItem(ctx context.Context, itemID string) error
}

// MigrateOptions controls an opt-in inline-to-folder trailer migration.
type MigrateOptions struct {
	DryRun  bool     `json:"dry_run"`
	Limit   int      `json:"limit,omitempty"`
	ItemIDs []string `json:"item_ids,omitempty"`
	Source  string   `json:"source,omitempty"`
}

// MigrateSidecar describes a matching non-video sidecar file handled alongside an inline trailer.
type MigrateSidecar struct {
	SourcePath      string `json:"source_path"`
	DestinationPath string `json:"destination_path,omitempty"`
	Status          string `json:"status"`
	Reason          string `json:"reason,omitempty"`
}

// MigrateEntry describes one inline trailer file evaluated or moved during migration.
type MigrateEntry struct {
	ItemID          string           `json:"item_id"`
	ItemName        string           `json:"item_name"`
	ItemType        string           `json:"item_type"`
	SourcePath      string           `json:"source_path"`
	DestinationPath string           `json:"destination_path,omitempty"`
	Status          string           `json:"status"`
	Reason          string           `json:"reason,omitempty"`
	Sidecars        []MigrateSidecar `json:"sidecars,omitempty"`
}

// MigrateSummary reports counts and per-file details for an inline trailer migration run.
type MigrateSummary struct {
	Source               string         `json:"source"`
	DryRun               bool           `json:"dry_run"`
	StartedAt            time.Time      `json:"started_at"`
	CompletedAt          time.Time      `json:"completed_at"`
	DurationMS           int64          `json:"duration_ms"`
	TotalItems           int            `json:"total_items"`
	ItemsWithInline      int            `json:"items_with_inline"`
	FilesFound           int            `json:"files_found"`
	PlannedCount         int            `json:"planned_count"`
	MovedCount           int            `json:"moved_count"`
	SidecarsPlannedCount int            `json:"sidecars_planned_count"`
	SidecarsMovedCount   int            `json:"sidecars_moved_count"`
	RefreshedCount       int            `json:"refreshed_count"`
	RefreshFailedCount   int            `json:"refresh_failed_count"`
	SkippedConflict      int            `json:"skipped_conflict"`
	SkippedSharedDir     int            `json:"skipped_shared_dir"`
	SkippedActiveJob     int            `json:"skipped_active_job"`
	SkippedSymlink       int            `json:"skipped_symlink"`
	SkippedInvalidPath   int            `json:"skipped_invalid_path"`
	FailedCount          int            `json:"failed_count"`
	Entries              []MigrateEntry `json:"entries"`
}

type migrateDirGroup struct {
	dir         string
	items       []jellyfin.MediaItem
	targetItems []jellyfin.MediaItem
	sharedDir   bool
}

// MigrateTrailers moves root-level inline trailer files (and matching sidecars) into each item's
// trailers subdirectory while preserving filenames, guarding shared folders, and refreshing items.
func (s *Scanner) MigrateTrailers(ctx context.Context, opts MigrateOptions) (*MigrateSummary, error) {
	if opts.Limit < 0 {
		return nil, fmt.Errorf("limit must be >= 0, got %d", opts.Limit)
	}

	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	started := time.Now().UTC()
	source := strings.TrimSpace(opts.Source)
	if source == "" {
		source = "manual"
	}

	// Always list the full media server library first so shared-directory detection cannot be
	// bypassed when opts.ItemIDs narrows the migration target.
	allItems, err := s.jf.ListMediaItems(ctx)
	if err != nil {
		redacted := s.redactor.Error(err)
		s.logger.Warn("media server migrate list failed", "server", s.cfg.ServerType(), "source", source, "err", redacted)
		return nil, fmt.Errorf("migrate failed: %s", redacted)
	}

	seriesByID := make(map[string]jellyfin.MediaItem)
	for _, it := range allItems {
		if strings.EqualFold(strings.TrimSpace(it.Type), "Series") {
			seriesByID[it.Id] = it
		}
	}

	allByID := make(map[string]jellyfin.MediaItem, len(allItems))
	eligibleAll := make([]jellyfin.MediaItem, 0, len(allItems))
	eligibleByID := make(map[string]jellyfin.MediaItem, len(allItems))
	for _, it := range allItems {
		allByID[it.Id] = it
		if !s.isEligibleMigrateItem(it) {
			continue
		}
		enriched := s.enrichSeasonItem(ctx, it, seriesByID)
		eligibleAll = append(eligibleAll, enriched)
		eligibleByID[enriched.Id] = enriched
	}

	var targetItems []jellyfin.MediaItem
	targetSet := make(map[string]struct{})
	skippedIneligibleTargets := 0
	if len(opts.ItemIDs) > 0 {
		seenInputs := make(map[string]struct{}, len(opts.ItemIDs))
		for _, rawID := range opts.ItemIDs {
			id := strings.TrimSpace(rawID)
			if id == "" {
				continue
			}
			if _, seen := seenInputs[id]; seen {
				continue
			}
			seenInputs[id] = struct{}{}

			if existing, ok := eligibleByID[id]; ok {
				if _, targeted := targetSet[existing.Id]; !targeted {
					targetSet[existing.Id] = struct{}{}
					targetItems = append(targetItems, existing)
				}
				continue
			}
			if ineligible, ok := allByID[id]; ok {
				skippedIneligibleTargets++
				s.logger.Debug("skipping ineligible targeted item during migrate", "item_id", ineligible.Id, "item_type", ineligible.Type)
				continue
			}
			fetched, getErr := s.jf.GetItem(ctx, id)
			if getErr != nil {
				return nil, fmt.Errorf("fetch item %s: %w", id, getErr)
			}
			if fetched == nil {
				return nil, fmt.Errorf("%w: %s", jellyfin.ErrNotFound, id)
			}
			if !s.isEligibleMigrateItem(*fetched) {
				skippedIneligibleTargets++
				s.logger.Debug("skipping ineligible targeted item during migrate", "item_id", fetched.Id, "item_type", fetched.Type)
				continue
			}
			enriched := s.enrichSeasonItem(ctx, *fetched, seriesByID)
			if _, targeted := targetSet[enriched.Id]; !targeted {
				targetSet[enriched.Id] = struct{}{}
				targetItems = append(targetItems, enriched)
			}
			if _, exists := eligibleByID[enriched.Id]; !exists {
				eligibleAll = append(eligibleAll, enriched)
				eligibleByID[enriched.Id] = enriched
			}
		}
	} else {
		targetItems = eligibleAll
		for _, it := range targetItems {
			targetSet[it.Id] = struct{}{}
		}
	}

	summary := &MigrateSummary{
		Source:             source,
		DryRun:             opts.DryRun,
		StartedAt:          started,
		TotalItems:         len(targetItems) + skippedIneligibleTargets,
		SkippedInvalidPath: skippedIneligibleTargets,
		Entries:            []MigrateEntry{},
	}

	groupsByDir := make(map[string]*migrateDirGroup)
	var groupOrder []*migrateDirGroup

	for _, item := range eligibleAll {
		mediaDir, pathErr := s.cfg.MediaPathMappings.ResolveMediaDir(s.cfg.MediaPath, item.Type, item.Path)
		if pathErr != nil {
			if _, targeted := targetSet[item.Id]; targeted {
				summary.SkippedInvalidPath++
				s.logger.Debug("skipping item with invalid/inaccessible path during migrate", "item_id", item.Id, "item", item.DisplayName(), "err", pathErr.Error())
			}
			continue
		}
		grp, ok := groupsByDir[mediaDir]
		if !ok {
			grp = &migrateDirGroup{dir: mediaDir}
			groupsByDir[mediaDir] = grp
			groupOrder = append(groupOrder, grp)
		}
		grp.items = append(grp.items, item)
		if _, targeted := targetSet[item.Id]; targeted {
			grp.targetItems = append(grp.targetItems, item)
		}
	}

	for _, grp := range groupOrder {
		grp.sharedDir = isSharedDistinctDir(grp.items)
	}

	for _, grp := range groupOrder {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(grp.targetItems) == 0 {
			continue
		}
		if opts.Limit > 0 && summary.reachedLimit(opts.DryRun, opts.Limit) {
			break
		}

		inlineFiles, detectErr := library.DetectInlineTrailers(grp.dir)
		if detectErr != nil {
			summary.SkippedInvalidPath++
			s.logger.Warn("failed inspecting inline trailers", "dir", grp.dir, "err", detectErr.Error())
			continue
		}
		if len(inlineFiles) == 0 {
			continue
		}

		primary := grp.targetItems[0]
		summary.ItemsWithInline += len(grp.targetItems)

		if grp.sharedDir {
			for _, srcPath := range inlineFiles {
				summary.FilesFound++
				summary.SkippedSharedDir++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:     primary.Id,
					ItemName:   primary.DisplayName(),
					ItemType:   primary.Type,
					SourcePath: srcPath,
					Status:     "skipped_shared_dir",
					Reason:     "media directory is shared by multiple distinct titles",
				})
			}
			continue
		}

		hasActiveJob, activeErr := s.hasAnyActiveJob(ctx, grp.items)
		if activeErr != nil {
			for _, srcPath := range inlineFiles {
				summary.FilesFound++
				summary.FailedCount++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:     primary.Id,
					ItemName:   primary.DisplayName(),
					ItemType:   primary.Type,
					SourcePath: srcPath,
					Status:     "failed",
					Reason:     s.redactor.Error(activeErr),
				})
			}
			continue
		}
		if hasActiveJob {
			for _, srcPath := range inlineFiles {
				summary.FilesFound++
				summary.SkippedActiveJob++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:     primary.Id,
					ItemName:   primary.DisplayName(),
					ItemType:   primary.Type,
					SourcePath: srcPath,
					Status:     "skipped_active_job",
					Reason:     "active download job exists for item",
				})
			}
			continue
		}

		dirMoved := false
		var movedPairs [][2]string
		claimedSidecars := make(map[string]struct{})

		for _, srcPath := range inlineFiles {
			if opts.Limit > 0 && summary.reachedLimit(opts.DryRun, opts.Limit) {
				break
			}
			summary.FilesFound++

			dstFilename := filepath.Base(srcPath)
			trailerDir, dstPath, valErr := library.ValidateInlineTrailerMove(
				s.cfg.MediaPath, grp.dir, srcPath, s.cfg.TrailerDirName, dstFilename,
			)
			if valErr != nil {
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Status:          recordMoveFailureStatus(summary, valErr),
					Reason:          s.redactor.Error(valErr),
				})
				continue
			}

			sidecarPaths, scListErr := library.DetectTrailerSidecars(grp.dir, srcPath)
			if scListErr != nil {
				s.logger.Warn("failed inspecting trailer sidecars", "dir", grp.dir, "trailer", srcPath, "err", scListErr.Error())
			}

			type pendingSidecar struct {
				src string
				dst string
			}
			var eligibleSidecars []pendingSidecar
			var entrySidecars []MigrateSidecar

			for _, scSrc := range sidecarPaths {
				if _, claimed := claimedSidecars[scSrc]; claimed {
					continue
				}
				_, scDst, scErr := library.ValidateInlineTrailerMove(
					s.cfg.MediaPath, grp.dir, scSrc, s.cfg.TrailerDirName, filepath.Base(scSrc),
				)
				if scErr != nil {
					claimedSidecars[scSrc] = struct{}{}
					entrySidecars = append(entrySidecars, MigrateSidecar{
						SourcePath:      scSrc,
						DestinationPath: scDst,
						Status:          classifySidecarError(scErr),
						Reason:          s.redactor.Error(scErr),
					})
					continue
				}
				eligibleSidecars = append(eligibleSidecars, pendingSidecar{src: scSrc, dst: scDst})
				if opts.DryRun {
					claimedSidecars[scSrc] = struct{}{}
					summary.SidecarsPlannedCount++
					entrySidecars = append(entrySidecars, MigrateSidecar{
						SourcePath:      scSrc,
						DestinationPath: scDst,
						Status:          "planned",
					})
				}
			}

			if opts.DryRun {
				summary.PlannedCount++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Status:          "planned",
					Sidecars:        entrySidecars,
				})
				continue
			}

			// Re-check active download jobs right before mutating disk in case a concurrent
			// request queued a job after the directory-level preflight.
			hasActiveNow, activeNowErr := s.hasAnyActiveJob(ctx, grp.items)
			if activeNowErr != nil {
				summary.FailedCount++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:     primary.Id,
					ItemName:   primary.DisplayName(),
					ItemType:   primary.Type,
					SourcePath: srcPath,
					Status:     "failed",
					Reason:     s.redactor.Error(activeNowErr),
				})
				continue
			}
			if hasActiveNow {
				summary.SkippedActiveJob++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:     primary.Id,
					ItemName:   primary.DisplayName(),
					ItemType:   primary.Type,
					SourcePath: srcPath,
					Status:     "skipped_active_job",
					Reason:     "active download job exists for item",
				})
				continue
			}

			if err := os.Mkdir(trailerDir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				summary.FailedCount++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Status:          "failed",
					Reason:          s.redactor.Error(err),
				})
				continue
			}

			// Re-verify the resolved trailer directory and destination path after directory creation.
			if _, _, recheckErr := library.ValidateExistingTrailerDestination(s.cfg.MediaPath, grp.dir, filepath.Base(trailerDir), dstFilename); recheckErr != nil {
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Status:          recordMoveFailureStatus(summary, recheckErr),
					Reason:          s.redactor.Error(recheckErr),
				})
				continue
			}

			if preErr := library.VerifyPreRename(srcPath, dstPath); preErr != nil {
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Status:          recordMoveFailureStatus(summary, preErr),
					Reason:          s.redactor.Error(preErr),
				})
				continue
			}

			if err := os.Rename(srcPath, dstPath); err != nil {
				summary.FailedCount++
				summary.Entries = append(summary.Entries, MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Status:          "failed",
					Reason:          s.redactor.Error(err),
				})
				continue
			}

			summary.PlannedCount++
			summary.MovedCount++
			dirMoved = true
			movedPairs = append(movedPairs, [2]string{srcPath, dstPath})

			for _, sc := range eligibleSidecars {
				claimedSidecars[sc.src] = struct{}{}
				if preErr := library.VerifyPreRename(sc.src, sc.dst); preErr != nil {
					entrySidecars = append(entrySidecars, MigrateSidecar{
						SourcePath:      sc.src,
						DestinationPath: sc.dst,
						Status:          classifySidecarError(preErr),
						Reason:          s.redactor.Error(preErr),
					})
					continue
				}
				summary.SidecarsPlannedCount++
				if scErr := os.Rename(sc.src, sc.dst); scErr != nil {
					entrySidecars = append(entrySidecars, MigrateSidecar{
						SourcePath:      sc.src,
						DestinationPath: sc.dst,
						Status:          "failed",
						Reason:          s.redactor.Error(scErr),
					})
					continue
				}
				summary.SidecarsMovedCount++
				entrySidecars = append(entrySidecars, MigrateSidecar{
					SourcePath:      sc.src,
					DestinationPath: sc.dst,
					Status:          "moved",
				})
			}

			summary.Entries = append(summary.Entries, MigrateEntry{
				ItemID:          primary.Id,
				ItemName:        primary.DisplayName(),
				ItemType:        primary.Type,
				SourcePath:      srcPath,
				DestinationPath: dstPath,
				Status:          "moved",
				Sidecars:        entrySidecars,
			})
		}

		if !opts.DryRun && dirMoved {
			updatedTrailers, detectErr := library.DetectLocalTrailers(grp.dir, s.cfg.TrailerDirName)
			if detectErr != nil {
				s.logger.Warn("failed refreshing local trailers after migration",
					"dir", grp.dir, "err", detectErr.Error())
			}
			refresher, canRefresh := s.jf.(itemRefresher)
			for _, it := range grp.items {
				if s.db != nil {
					trailersForDB := updatedTrailers
					canUpdateLocal := detectErr == nil
					if !canUpdateLocal {
						trailersForDB, canUpdateLocal = mergeMovedLocalTrailers(ctx, s.db, it.Id, movedPairs)
					}
					if canUpdateLocal {
						if err := s.db.UpdateItemLocalTrailers(ctx, it.Id, trailersForDB); err != nil {
							s.logger.Warn("failed updating item local trailers after migration",
								"item_id", it.Id, "err", s.redactor.Error(err))
						}
					}
					for _, pair := range movedPairs {
						if err := s.db.UpdateDownloadedTrailerPath(ctx, it.Id, pair[0], pair[1]); err != nil {
							s.logger.Warn("failed updating downloaded trailer path after migration",
								"item_id", it.Id, "err", s.redactor.Error(err))
						}
					}
				}
				if canRefresh {
					if refErr := refresher.RefreshItem(ctx, it.Id); refErr != nil {
						summary.RefreshFailedCount++
						s.logger.Warn("media server item refresh failed after trailer migration",
							"server", s.cfg.ServerType(), "item_id", it.Id, "err", s.redactor.Error(refErr))
					} else {
						summary.RefreshedCount++
					}
				}
			}
		}
	}

	completed := time.Now().UTC()
	summary.CompletedAt = completed
	summary.DurationMS = completed.Sub(started).Milliseconds()

	s.logger.Info(
		"trailer migration completed",
		"source", summary.Source,
		"dry_run", summary.DryRun,
		"files_found", summary.FilesFound,
		"planned", summary.PlannedCount,
		"moved", summary.MovedCount,
		"sidecars_moved", summary.SidecarsMovedCount,
		"skipped_conflict", summary.SkippedConflict,
		"skipped_shared_dir", summary.SkippedSharedDir,
		"skipped_active_job", summary.SkippedActiveJob,
		"skipped_symlink", summary.SkippedSymlink,
		"failed", summary.FailedCount,
	)

	return summary, nil
}

func (s *MigrateSummary) reachedLimit(dryRun bool, limit int) bool {
	if limit <= 0 {
		return false
	}
	if dryRun {
		return s.PlannedCount >= limit
	}
	return s.MovedCount >= limit
}

func (s *Scanner) hasAnyActiveJob(ctx context.Context, items []jellyfin.MediaItem) (bool, error) {
	if s.db == nil {
		return false, nil
	}
	for _, it := range items {
		active, err := s.db.GetActiveJobsForItem(ctx, it.Id)
		if err != nil {
			return false, err
		}
		if len(active) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func (s *Scanner) isEligibleMigrateItem(it jellyfin.MediaItem) bool {
	if strings.EqualFold(strings.TrimSpace(it.Type), "Season") {
		if !s.cfg.SeasonTrailers || strings.EqualFold(strings.TrimSpace(it.LocationType), "Virtual") || it.IndexNumber == nil || *it.IndexNumber <= 0 {
			return false
		}
	}
	return true
}

func recordMoveFailureStatus(summary *MigrateSummary, err error) string {
	switch {
	case errors.Is(err, library.ErrSymlinkEscape):
		summary.SkippedSymlink++
		return "skipped_symlink"
	case errors.Is(err, library.ErrDestinationExists):
		summary.SkippedConflict++
		return "skipped_conflict"
	default:
		summary.FailedCount++
		return "failed"
	}
}

func classifySidecarError(err error) string {
	switch {
	case errors.Is(err, library.ErrSymlinkEscape):
		return "skipped_symlink"
	case errors.Is(err, library.ErrDestinationExists):
		return "skipped_conflict"
	default:
		return "failed"
	}
}

func mergeMovedLocalTrailers(ctx context.Context, db *database.DB, itemID string, movedPairs [][2]string) ([]string, bool) {
	item, err := db.GetItem(ctx, itemID)
	if err != nil {
		return nil, false
	}
	byOld := make(map[string]string, len(movedPairs))
	for _, pair := range movedPairs {
		byOld[pair[0]] = pair[1]
	}
	seen := make(map[string]struct{}, len(item.LocalTrailers)+len(movedPairs))
	merged := make([]string, 0, len(item.LocalTrailers)+len(movedPairs))
	add := func(p string) {
		if p == "" {
			return
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			merged = append(merged, p)
		}
	}
	for _, p := range item.LocalTrailers {
		if repl, ok := byOld[p]; ok {
			add(repl)
		} else {
			add(p)
		}
	}
	for _, pair := range movedPairs {
		add(pair[1])
	}
	sort.Strings(merged)
	return merged, true
}

func isSharedDistinctDir(items []jellyfin.MediaItem) bool {
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if !isSameTitle(items[i], items[j]) {
				return true
			}
		}
	}
	return false
}

func isSameTitle(a, b jellyfin.MediaItem) bool {
	if !strings.EqualFold(strings.TrimSpace(a.Type), strings.TrimSpace(b.Type)) {
		return false
	}
	isSeason := strings.EqualFold(strings.TrimSpace(a.Type), "Season")
	if isSeason {
		if sa, sb := strings.TrimSpace(a.SeriesId), strings.TrimSpace(b.SeriesId); sa != "" && sb != "" && sa != sb {
			return false
		}
		if a.IndexNumber == nil || b.IndexNumber == nil || *a.IndexNumber != *b.IndexNumber {
			return false
		}
	}
	for _, key := range []string{"tmdb", "imdb", "tvdb"} {
		va := effectiveProviderID(a, key)
		vb := effectiveProviderID(b, key)
		if va != "" && vb != "" {
			return strings.EqualFold(va, vb)
		}
	}
	if isSeason {
		if sa, sb := normalizeComparableTitle(a.SeriesName), normalizeComparableTitle(b.SeriesName); sa != "" || sb != "" {
			if sa != sb {
				return false
			}
		}
	}
	return normalizeComparableTitle(a.Name) == normalizeComparableTitle(b.Name) &&
		a.ProductionYear == b.ProductionYear
}

func effectiveProviderID(item jellyfin.MediaItem, key string) string {
	providers := item.ProviderIds
	if strings.EqualFold(strings.TrimSpace(item.Type), "Season") && len(item.SeriesProviderIds) > 0 {
		providers = item.SeriesProviderIds
	}
	for k, v := range providers {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func normalizeComparableTitle(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(raw)), " "))
}
