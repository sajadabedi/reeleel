package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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

	eligibleAll := make([]jellyfin.MediaItem, 0, len(allItems))
	eligibleByID := make(map[string]jellyfin.MediaItem, len(allItems))
	for _, it := range allItems {
		if strings.EqualFold(strings.TrimSpace(it.Type), "Season") {
			if !s.cfg.SeasonTrailers || strings.EqualFold(strings.TrimSpace(it.LocationType), "Virtual") || it.IndexNumber == nil || *it.IndexNumber <= 0 {
				continue
			}
		}
		enriched := s.enrichSeasonItem(ctx, it, seriesByID)
		eligibleAll = append(eligibleAll, enriched)
		eligibleByID[enriched.Id] = enriched
	}

	var targetItems []jellyfin.MediaItem
	targetSet := make(map[string]struct{})
	if len(opts.ItemIDs) > 0 {
		for _, rawID := range opts.ItemIDs {
			id := strings.TrimSpace(rawID)
			if id == "" {
				continue
			}
			if _, seen := targetSet[id]; seen {
				continue
			}
			if existing, ok := eligibleByID[id]; ok {
				targetSet[id] = struct{}{}
				targetItems = append(targetItems, existing)
				continue
			}
			fetched, getErr := s.jf.GetItem(ctx, id)
			if getErr != nil {
				return nil, fmt.Errorf("fetch item %s: %w", id, getErr)
			}
			if fetched == nil {
				return nil, fmt.Errorf("%w: %s", jellyfin.ErrNotFound, id)
			}
			enriched := s.enrichSeasonItem(ctx, *fetched, seriesByID)
			targetSet[id] = struct{}{}
			targetItems = append(targetItems, enriched)
			eligibleAll = append(eligibleAll, enriched)
			eligibleByID[enriched.Id] = enriched
		}
	} else {
		targetItems = eligibleAll
		for _, it := range targetItems {
			targetSet[it.Id] = struct{}{}
		}
	}

	summary := &MigrateSummary{
		Source:     source,
		DryRun:     opts.DryRun,
		StartedAt:  started,
		TotalItems: len(targetItems),
		Entries:    []MigrateEntry{},
	}

	groupsByDir := make(map[string]*migrateDirGroup)
	var groupOrder []*migrateDirGroup

	for _, item := range eligibleAll {
		mediaDir, pathErr := library.ResolveMediaDir(s.cfg.MediaPath, item.Type, item.Path)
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
				entry := MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Reason:          s.redactor.Error(valErr),
				}
				switch {
				case errors.Is(valErr, library.ErrSymlinkEscape):
					entry.Status = "skipped_symlink"
					summary.SkippedSymlink++
				case errors.Is(valErr, library.ErrDestinationExists):
					entry.Status = "skipped_conflict"
					summary.SkippedConflict++
				default:
					entry.Status = "failed"
					summary.FailedCount++
				}
				summary.Entries = append(summary.Entries, entry)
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
				_, scDst, scErr := library.ValidateInlineTrailerMove(
					s.cfg.MediaPath, grp.dir, scSrc, s.cfg.TrailerDirName, filepath.Base(scSrc),
				)
				if scErr != nil {
					scEntry := MigrateSidecar{
						SourcePath:      scSrc,
						DestinationPath: scDst,
						Reason:          s.redactor.Error(scErr),
					}
					switch {
					case errors.Is(scErr, library.ErrSymlinkEscape):
						scEntry.Status = "skipped_symlink"
					case errors.Is(scErr, library.ErrDestinationExists):
						scEntry.Status = "skipped_conflict"
					default:
						scEntry.Status = "failed"
					}
					entrySidecars = append(entrySidecars, scEntry)
					continue
				}
				eligibleSidecars = append(eligibleSidecars, pendingSidecar{src: scSrc, dst: scDst})
				if opts.DryRun {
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

			if err := os.MkdirAll(trailerDir, 0o755); err != nil {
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

			// Re-verify destination symlink safety after directory creation.
			effectiveDirName := library.ResolveExistingTrailerDirName(grp.dir, s.cfg.TrailerDirName)
			if _, _, recheckErr := library.ValidateTrailerDestination(s.cfg.MediaPath, grp.dir, effectiveDirName, dstFilename); recheckErr != nil {
				entry := MigrateEntry{
					ItemID:          primary.Id,
					ItemName:        primary.DisplayName(),
					ItemType:        primary.Type,
					SourcePath:      srcPath,
					DestinationPath: dstPath,
					Reason:          s.redactor.Error(recheckErr),
				}
				if errors.Is(recheckErr, library.ErrSymlinkEscape) {
					entry.Status = "skipped_symlink"
					summary.SkippedSymlink++
				} else {
					entry.Status = "failed"
					summary.FailedCount++
				}
				summary.Entries = append(summary.Entries, entry)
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
			updatedTrailers, _ := library.DetectLocalTrailers(grp.dir, s.cfg.TrailerDirName)
			refresher, canRefresh := s.jf.(itemRefresher)
			for _, it := range grp.items {
				if s.db != nil {
					_ = s.db.UpdateItemLocalTrailers(ctx, it.Id, updatedTrailers)
					for _, pair := range movedPairs {
						_ = s.db.UpdateDownloadedTrailerPath(ctx, it.Id, pair[0], pair[1])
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

func isSharedDistinctDir(items []jellyfin.MediaItem) bool {
	if len(items) <= 1 {
		return false
	}
	first := items[0]
	for _, other := range items[1:] {
		if !isSameTitle(first, other) {
			return true
		}
	}
	return false
}

func isSameTitle(a, b jellyfin.MediaItem) bool {
	if !strings.EqualFold(strings.TrimSpace(a.Type), strings.TrimSpace(b.Type)) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(a.Type), "Season") {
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
