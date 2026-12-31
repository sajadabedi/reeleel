package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
	"github.com/sajadabedi/reeleel/internal/library"
)

const discoveryPermanentFailureCooldown = 7 * 24 * time.Hour

type permanentFailureKey struct {
	itemID     string
	trailerKey string
}

// JellyfinInventory defines the Jellyfin endpoints needed by the scanner.
type JellyfinInventory interface {
	ListMediaItems(ctx context.Context) ([]jellyfin.MediaItem, error)
	GetItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error)
}

// JobQueuer defines job enqueuing operations needed by the scanner.
type JobQueuer interface {
	Enqueue(ctx context.Context, req jobs.EnqueueRequest) (database.JobRecord, error)
}

// ScanOptions controls a library scan invocation.
type ScanOptions struct {
	DryRun              bool     `json:"dry_run"`
	QueueMissing        bool     `json:"queue_missing"`
	OnlyNew             bool     `json:"only_new"`
	TrailerDownloadMode string   `json:"trailer_download_mode,omitempty"`
	ItemIDs             []string `json:"item_ids,omitempty"`
	Limit               int      `json:"limit,omitempty"`
	Source              string   `json:"source,omitempty"`
}

// ScanSummary describes the outcome of a completed scan.
type ScanSummary struct {
	Source                  string    `json:"source"`
	DryRun                  bool      `json:"dry_run"`
	QueueMissing            bool      `json:"queue_missing"`
	OnlyNew                 bool      `json:"only_new"`
	TrailerDownloadMode     string    `json:"trailer_download_mode"`
	StartedAt               time.Time `json:"started_at"`
	CompletedAt             time.Time `json:"completed_at"`
	DurationMS              int64     `json:"duration_ms"`
	TotalItems              int       `json:"total_items"`
	AlreadyPresentCount     int       `json:"already_present_count"`
	MissingCount            int       `json:"missing_count"`
	MissingTrailersCount    int       `json:"missing_trailers_count"`
	QueuedCount             int       `json:"queued_count"`
	SkippedExistingJob      int       `json:"skipped_existing_job"`
	SkippedDuplicateDir     int       `json:"skipped_duplicate_dir"`
	SkippedInvalidPath      int       `json:"skipped_invalid_path"`
	SkippedNoCandidates     int       `json:"skipped_no_candidates"`
	SkippedPermanentFailure int       `json:"skipped_permanent_failure"`
	SkippedNotNew           int       `json:"skipped_not_new"`
	EstablishedBaseline     bool      `json:"established_baseline"`
	PrunedRemovedItems      int64     `json:"pruned_removed_items"`
}

// StatusSnapshot reports the scanner's latest state for /api/v1/status.
type StatusSnapshot struct {
	Scanning        bool         `json:"scanning"`
	LastScanAt      *time.Time   `json:"last_scan_at,omitempty"`
	LastScanError   string       `json:"last_scan_error,omitempty"`
	LastScanSummary *ScanSummary `json:"last_scan_summary,omitempty"`
}

// Scanner coordinates Jellyfin inventory syncing, local trailer reconciliation, and job queuing.
type Scanner struct {
	cfg      config.Config
	db       *database.DB
	jf       JellyfinInventory
	queuer   JobQueuer
	redactor *config.Redactor
	logger   *slog.Logger
	nowFn    func() time.Time

	scanMu    sync.Mutex
	stateMu   sync.Mutex
	scanning  bool
	lastAt    time.Time
	lastErr   string
	lastSum   *ScanSummary
	cancelSch context.CancelFunc
	wg        sync.WaitGroup
}

// New creates a Scanner.
func New(cfg config.Config, db *database.DB, jf JellyfinInventory, queuer JobQueuer, redactor *config.Redactor, logger *slog.Logger) *Scanner {
	if logger == nil {
		logger = slog.Default()
	}
	if redactor == nil {
		redactor = cfg.NewRedactor()
	}
	s := &Scanner{
		cfg:      cfg,
		db:       db,
		jf:       jf,
		queuer:   queuer,
		redactor: redactor,
		logger:   logger,
		nowFn:    func() time.Time { return time.Now().UTC() },
	}
	s.loadPersistedStatus(context.Background())
	return s
}

// StartScheduler starts startup and periodic scans in the background.
func (s *Scanner) StartScheduler(ctx context.Context) {
	s.stateMu.Lock()
	if s.cancelSch != nil {
		s.stateMu.Unlock()
		return
	}
	schCtx, cancel := context.WithCancel(ctx)
	s.cancelSch = cancel
	s.stateMu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()

		if s.cfg.StartupScanDelay > 0 {
			timer := time.NewTimer(s.cfg.StartupScanDelay)
			select {
			case <-schCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}

		if schCtx.Err() != nil {
			return
		}
		opts := ScanOptions{
			QueueMissing: s.cfg.AutoDownloadMode == "all" || s.cfg.AutoDownloadMode == "new",
			OnlyNew:      s.cfg.AutoDownloadMode == "new",
			Source:       "startup",
		}
		_, _ = s.RunScan(schCtx, opts)

		if s.cfg.ScanInterval <= 0 {
			return
		}
		ticker := time.NewTicker(s.cfg.ScanInterval)
		defer ticker.Stop()

		opts.Source = "scheduled"
		for {
			select {
			case <-schCtx.Done():
				return
			case <-ticker.C:
				_, _ = s.RunScan(schCtx, opts)
			}
		}
	}()
}

// StopScheduler stops background scheduled scans and waits for completion.
func (s *Scanner) StopScheduler(ctx context.Context) error {
	s.stateMu.Lock()
	cancel := s.cancelSch
	s.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ScanSingleItem scans a single Jellyfin item ID (for webhook or targeted refresh).
func (s *Scanner) ScanSingleItem(ctx context.Context, itemID string, queueIfMissing bool, source string) (*ScanSummary, error) {
	return s.RunScan(ctx, ScanOptions{
		ItemIDs:      []string{itemID},
		QueueMissing: queueIfMissing,
		Source:       source,
	})
}

// RunScan queries Jellyfin, reconciles filesystem trailer presence, and optionally queues missing items.
func (s *Scanner) RunScan(ctx context.Context, opts ScanOptions) (*ScanSummary, error) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	started := s.nowFn().UTC()
	source := opts.Source
	if source == "" {
		source = "manual"
	}
	trailerMode := strings.ToLower(strings.TrimSpace(opts.TrailerDownloadMode))
	if trailerMode == "" {
		trailerMode = s.cfg.EffectiveTrailerDownloadMode()
	}
	if trailerMode != config.TrailerDownloadModeAll && trailerMode != config.TrailerDownloadModeBest {
		return nil, fmt.Errorf("trailer_download_mode must be one of all, best; got %q", trailerMode)
	}

	s.setScanning(true)
	defer s.setScanning(false)

	var jfItems []jellyfin.MediaItem
	var err error
	fullScan := len(opts.ItemIDs) == 0
	baselineOnly := false
	seasonBaselineOnly := false
	if opts.OnlyNew && fullScan {
		if _, metaErr := s.db.GetScanMetadata(ctx, "baseline_completed"); errors.Is(metaErr, database.ErrNotFound) {
			baselineOnly = true
		} else if metaErr != nil {
			return nil, fmt.Errorf("read baseline state: %w", metaErr)
		}
		if s.cfg.SeasonTrailers {
			if _, metaErr := s.db.GetScanMetadata(ctx, "season_baseline_completed"); errors.Is(metaErr, database.ErrNotFound) {
				seasonBaselineOnly = true
			} else if metaErr != nil {
				return nil, fmt.Errorf("read season baseline state: %w", metaErr)
			}
		}
	}

	if fullScan {
		jfItems, err = s.jf.ListMediaItems(ctx)
	} else {
		for _, id := range opts.ItemIDs {
			it, getErr := s.jf.GetItem(ctx, id)
			if getErr != nil {
				err = getErr
				break
			}
			if it != nil {
				jfItems = append(jfItems, *it)
			}
		}
	}

	if err != nil {
		redacted := s.redactor.Error(err)
		s.recordError(ctx, redacted)
		s.logger.Warn("media server scan failed", "server", s.cfg.ServerType(), "source", source, "err", redacted)
		return nil, fmt.Errorf("scan failed: %s", redacted)
	}

	seriesByID := make(map[string]jellyfin.MediaItem)
	eligibleItems := make([]jellyfin.MediaItem, 0, len(jfItems))
	for _, it := range jfItems {
		if strings.EqualFold(strings.TrimSpace(it.Type), "Series") {
			seriesByID[it.Id] = it
		}
		if strings.EqualFold(strings.TrimSpace(it.Type), "Season") && (fullScan || source == "webhook") {
			if !s.cfg.SeasonTrailers || strings.EqualFold(strings.TrimSpace(it.LocationType), "Virtual") || it.IndexNumber == nil || *it.IndexNumber <= 0 {
				continue
			}
		}
		eligibleItems = append(eligibleItems, it)
	}
	jfItems = eligibleItems

	summary := &ScanSummary{
		Source:              source,
		DryRun:              opts.DryRun,
		QueueMissing:        opts.QueueMissing && !opts.DryRun,
		OnlyNew:             opts.OnlyNew,
		TrailerDownloadMode: trailerMode,
		EstablishedBaseline: baselineOnly,
		StartedAt:           started,
		TotalItems:          len(jfItems),
	}

	presentIDs := make(map[string]struct{}, len(jfItems))
	queuedDirs := make(map[string]struct{})

	var permFailures map[permanentFailureKey]database.PermanentFailureRecord
	if summary.QueueMissing && s.queuer != nil {
		if rows, pfErr := s.db.ListActivePermanentFailures(ctx); pfErr != nil {
			s.logger.Warn("failed loading permanent failure history", "err", s.redactor.Error(pfErr))
		} else if len(rows) > 0 {
			permFailures = make(map[permanentFailureKey]database.PermanentFailureRecord, len(rows))
			for _, r := range rows {
				if downloader.IsLocalDestinationError(r.LastError) {
					continue
				}
				permFailures[permanentFailureKey{itemID: r.JellyfinItemID, trailerKey: r.TrailerKey}] = r
			}
		}
	}

	for _, item := range jfItems {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		presentIDs[item.Id] = struct{}{}
		item = s.enrichSeasonItem(ctx, item, seriesByID)
		itemBaselineOnly := baselineOnly || (seasonBaselineOnly && strings.EqualFold(strings.TrimSpace(item.Type), "Season"))

		mediaDir, pathErr := s.cfg.MediaPathMappings.ResolveMediaDir(s.cfg.MediaPath, item.Type, item.Path)
		if pathErr != nil {
			summary.SkippedInvalidPath++
			s.logger.Debug("skipping item with invalid/inaccessible path", "item_id", item.Id, "item", item.DisplayName(), "err", pathErr.Error())
			continue
		}

		localTrailers, detectErr := library.DetectLocalTrailers(mediaDir, s.cfg.TrailerDirName)
		if detectErr != nil {
			summary.SkippedInvalidPath++
			s.logger.Warn("failed inspecting local trailers", "item_id", item.Id, "dir", mediaDir, "err", detectErr.Error())
			continue
		}

		hasLocal := len(localTrailers) > 0
		localIdx, recErr := jobs.ReconcileDownloadedTrailers(ctx, s.db, item.Id, localTrailers)
		if recErr != nil {
			s.logger.Warn("failed reconciling downloaded trailers", "item_id", item.Id, "err", s.redactor.Error(recErr))
			continue
		}

		wasKnown := true
		var prevItem *database.ItemRecord
		prevRemoteKeys := make(map[string]struct{})
		if opts.OnlyNew && !itemBaselineOnly {
			var getErr error
			prevItem, getErr = s.db.GetItem(ctx, item.Id)
			if errors.Is(getErr, database.ErrNotFound) {
				wasKnown = false
			} else if getErr != nil {
				s.logger.Warn("failed checking existing inventory item", "item_id", item.Id, "err", s.redactor.Error(getErr))
				continue
			} else if prevItem != nil {
				for _, rt := range prevItem.RemoteTrailers {
					if id, idErr := candidates.IdentifyTrailer(rt.Url); idErr == nil {
						prevRemoteKeys[id.CanonicalKey] = struct{}{}
					}
				}
			}
		}

		rec := buildItemRecord(item, mediaDir, localTrailers)

		priority := jobs.PriorityBackfill
		if source == "webhook" {
			priority = jobs.PriorityHigh
		}
		strict := s.cfg.TrailerLanguageStrict

		if trailerMode == config.TrailerDownloadModeAll {
			remoteCands := candidates.DeduplicateRemoteTrailers(item.RemoteTrailers)
			if len(remoteCands) > 0 {
				var missingCands []candidates.RemoteTrailerCandidate
				for _, rc := range remoteCands {
					if _, found := localIdx.Find(rc.Identity); !found {
						missingCands = append(missingCands, rc)
					}
				}
				if len(missingCands) == 0 {
					if upsertErr := s.db.UpsertItem(ctx, rec); upsertErr != nil {
						s.logger.Warn("failed upserting item", "item_id", item.Id, "err", s.redactor.Error(upsertErr))
						continue
					}
					summary.AlreadyPresentCount++
					continue
				}

				summary.MissingCount++
				summary.MissingTrailersCount += len(missingCands)
				if !summary.QueueMissing || s.queuer == nil {
					if upsertErr := s.db.UpsertItem(ctx, rec); upsertErr != nil {
						s.logger.Warn("failed upserting item", "item_id", item.Id, "err", s.redactor.Error(upsertErr))
					}
					continue
				}

				if opts.OnlyNew && itemBaselineOnly {
					if upsertErr := s.db.UpsertItem(ctx, rec); upsertErr != nil {
						s.logger.Warn("failed upserting item", "item_id", item.Id, "err", s.redactor.Error(upsertErr))
						continue
					}
					summary.SkippedNotNew++
					continue
				}

				toQueue := missingCands
				if opts.OnlyNew && wasKnown {
					var newlyAdded []candidates.RemoteTrailerCandidate
					for _, rc := range missingCands {
						if _, seen := prevRemoteKeys[rc.Identity.CanonicalKey]; !seen {
							newlyAdded = append(newlyAdded, rc)
						}
					}
					if len(newlyAdded) == 0 {
						if upsertErr := s.db.UpsertItem(ctx, rec); upsertErr != nil {
							s.logger.Warn("failed upserting item", "item_id", item.Id, "err", s.redactor.Error(upsertErr))
							continue
						}
						summary.SkippedNotNew++
						continue
					}
					toQueue = newlyAdded
				}

				if _, dupDir := queuedDirs[mediaDir]; dupDir {
					if opts.OnlyNew && !wasKnown {
						continue
					}
					if opts.OnlyNew && prevItem != nil {
						rec.RemoteTrailers = prevItem.RemoteTrailers
					}
					if upsertErr := s.db.UpsertItem(ctx, rec); upsertErr != nil {
						s.logger.Warn("failed upserting item", "item_id", item.Id, "err", s.redactor.Error(upsertErr))
						continue
					}
					summary.SkippedDuplicateDir++
					continue
				}

				dirTouched := false
				queuedForItem := 0
				deferredKeys := make(map[string]struct{})
				if len(permFailures) > 0 {
					filtered := toQueue[:0]
					for _, rc := range toQueue {
						if pf, skip := permFailures[permanentFailureKey{itemID: item.Id, trailerKey: rc.Identity.CanonicalKey}]; skip {
							summary.SkippedPermanentFailure++
							s.logger.Debug("skipping permanently unavailable trailer", "item_id", item.Id, "trailer_key", rc.Identity.CanonicalKey, "last_error", pf.LastError)
							continue
						}
						filtered = append(filtered, rc)
					}
					toQueue = filtered
				}
				for idx, rc := range toQueue {
					if opts.Limit > 0 && summary.QueuedCount >= opts.Limit {
						if opts.OnlyNew {
							for _, rem := range toQueue[idx:] {
								deferredKeys[rem.Identity.CanonicalKey] = struct{}{}
							}
						}
						break
					}
					_, qErr := s.queuer.Enqueue(ctx, jobs.EnqueueRequest{
						ItemID:          item.Id,
						ItemName:        item.DisplayName(),
						ItemType:        item.Type,
						ItemDateCreated: rec.DateCreated,
						Priority:        priority,
						CandidateURL:    rc.Identity.NormalizedURL,
						VideoID:         rc.Identity.YouTubeID,
						TrailerKey:      rc.Identity.CanonicalKey,
						TrailerName:     rc.Name,
						DownloadMode:    config.TrailerDownloadModeAll,
						MaxHeight:       s.cfg.MaxHeight,
						Languages:       s.cfg.TrailerLanguages,
						StrictLanguage:  &strict,
						Source:          source,
					})
					if qErr != nil {
						if errors.Is(qErr, database.ErrActiveJobExists) {
							summary.SkippedExistingJob++
							dirTouched = true
							continue
						}
						s.logger.Warn("failed queuing missing trailer", "item_id", item.Id, "trailer_key", rc.Identity.CanonicalKey, "err", s.redactor.Error(qErr))
						continue
					}
					dirTouched = true
					queuedForItem++
					summary.QueuedCount++
				}
				if dirTouched {
					queuedDirs[mediaDir] = struct{}{}
				}

				if opts.OnlyNew && len(deferredKeys) > 0 {
					if !wasKnown && queuedForItem == 0 {
						continue
					}
					rec.RemoteTrailers = filterOutRemoteKeys(rec.RemoteTrailers, deferredKeys)
				}
				if upsertErr := s.db.UpsertItem(ctx, rec); upsertErr != nil {
					s.logger.Warn("failed upserting item", "item_id", item.Id, "err", s.redactor.Error(upsertErr))
				}
				continue
			}
		}

		// Best mode, or all mode when RemoteTrailers has no valid entries (e.g., TMDb fallback / Seasons).
		if opts.OnlyNew && !itemBaselineOnly && summary.QueueMissing && s.queuer != nil && !hasLocal && !wasKnown && opts.Limit > 0 && summary.QueuedCount >= opts.Limit {
			summary.MissingCount++
			summary.MissingTrailersCount++
			continue
		}

		var discoveryPermFail *database.PermanentFailureRecord
		if !hasLocal {
			if pf, ok := permFailures[permanentFailureKey{itemID: item.Id, trailerKey: ""}]; ok && started.Sub(pf.FailedAt) < discoveryPermanentFailureCooldown {
				if len(item.RemoteTrailers) > 0 && prevItem == nil {
					if loaded, loadErr := s.db.GetItem(ctx, item.Id); loadErr == nil {
						prevItem = loaded
					}
				}
				if !hasNewRemoteTrailer(prevItem, item) {
					discoveryPermFail = &pf
				}
			}
		}

		if upsertErr := s.db.UpsertItem(ctx, rec); upsertErr != nil {
			s.logger.Warn("failed upserting item", "item_id", item.Id, "err", s.redactor.Error(upsertErr))
			continue
		}

		if hasLocal {
			summary.AlreadyPresentCount++
			continue
		}

		summary.MissingCount++
		summary.MissingTrailersCount++
		if !summary.QueueMissing || s.queuer == nil {
			continue
		}
		if opts.OnlyNew && (itemBaselineOnly || wasKnown) {
			summary.SkippedNotNew++
			continue
		}
		if discoveryPermFail != nil {
			summary.SkippedPermanentFailure++
			s.logger.Debug("skipping item with recent permanent discovery failure", "item_id", item.Id, "last_error", discoveryPermFail.LastError)
			continue
		}
		if opts.Limit > 0 && summary.QueuedCount >= opts.Limit {
			continue
		}

		if _, dupDir := queuedDirs[mediaDir]; dupDir {
			summary.SkippedDuplicateDir++
			continue
		}

		if !hasPotentialCandidate(item, s.cfg.TMDBAPIKey != "") {
			summary.SkippedNoCandidates++
			continue
		}

		_, qErr := s.queuer.Enqueue(ctx, jobs.EnqueueRequest{
			ItemID:          item.Id,
			ItemName:        item.DisplayName(),
			ItemType:        item.Type,
			ItemDateCreated: rec.DateCreated,
			Priority:        priority,
			DownloadMode:    trailerMode,
			MaxHeight:       s.cfg.MaxHeight,
			Languages:       s.cfg.TrailerLanguages,
			StrictLanguage:  &strict,
			Source:          source,
		})
		if qErr != nil {
			if errors.Is(qErr, database.ErrActiveJobExists) {
				summary.SkippedExistingJob++
				queuedDirs[mediaDir] = struct{}{}
				continue
			}
			s.logger.Warn("failed queuing missing trailer", "item_id", item.Id, "err", s.redactor.Error(qErr))
			continue
		}

		queuedDirs[mediaDir] = struct{}{}
		summary.QueuedCount++
	}

	if fullScan {
		pruned, pruneErr := s.db.PruneItemsMissingFrom(ctx, presentIDs)
		if pruneErr != nil {
			s.logger.Warn("failed pruning removed items", "err", s.redactor.Error(pruneErr))
		} else {
			summary.PrunedRemovedItems = pruned
		}
		nowStr := s.nowFn().UTC().Format(time.RFC3339Nano)
		if metaErr := s.db.SetScanMetadata(ctx, "baseline_completed", nowStr); metaErr != nil {
			s.logger.Warn("failed recording scan baseline", "err", s.redactor.Error(metaErr))
		}
		if s.cfg.SeasonTrailers {
			if metaErr := s.db.SetScanMetadata(ctx, "season_baseline_completed", nowStr); metaErr != nil {
				s.logger.Warn("failed recording season scan baseline", "err", s.redactor.Error(metaErr))
			}
		}
	}

	completed := s.nowFn().UTC()
	summary.CompletedAt = completed
	summary.DurationMS = completed.Sub(started).Milliseconds()
	s.recordSuccess(ctx, summary)

	s.logger.Info(
		"scan completed",
		"source", summary.Source,
		"total", summary.TotalItems,
		"present", summary.AlreadyPresentCount,
		"missing", summary.MissingCount,
		"queued", summary.QueuedCount,
		"skipped_permanent_failure", summary.SkippedPermanentFailure,
		"dry_run", summary.DryRun,
	)
	return summary, nil
}

// Status returns the current scan state and last scan summary.
func (s *Scanner) Status() StatusSnapshot {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	snap := StatusSnapshot{
		Scanning:      s.scanning,
		LastScanError: s.lastErr,
	}
	if !s.lastAt.IsZero() {
		t := s.lastAt
		snap.LastScanAt = &t
	}
	if s.lastSum != nil {
		cp := *s.lastSum
		snap.LastScanSummary = &cp
	}
	return snap
}

func (s *Scanner) setScanning(active bool) {
	s.stateMu.Lock()
	s.scanning = active
	s.stateMu.Unlock()
}

func (s *Scanner) recordError(ctx context.Context, msg string) {
	now := time.Now().UTC()
	s.stateMu.Lock()
	s.lastAt = now
	s.lastErr = msg
	s.stateMu.Unlock()
	_ = s.db.SetScanMetadata(ctx, "last_scan_at", now.Format(time.RFC3339Nano))
	_ = s.db.SetScanMetadata(ctx, "last_scan_error", msg)
}

func (s *Scanner) recordSuccess(ctx context.Context, summary *ScanSummary) {
	s.stateMu.Lock()
	s.lastAt = summary.CompletedAt
	s.lastErr = ""
	cp := *summary
	s.lastSum = &cp
	s.stateMu.Unlock()

	_ = s.db.SetScanMetadata(ctx, "last_scan_at", summary.CompletedAt.Format(time.RFC3339Nano))
	_ = s.db.SetScanMetadata(ctx, "last_scan_error", "")
	if b, err := json.Marshal(summary); err == nil {
		_ = s.db.SetScanMetadata(ctx, "last_scan_summary", string(b))
	}
}

func (s *Scanner) loadPersistedStatus(ctx context.Context) {
	if s.db == nil {
		return
	}
	if rawAt, err := s.db.GetScanMetadata(ctx, "last_scan_at"); err == nil && rawAt != "" {
		if t, parseErr := time.Parse(time.RFC3339Nano, rawAt); parseErr == nil {
			s.lastAt = t
		}
	}
	if rawErr, err := s.db.GetScanMetadata(ctx, "last_scan_error"); err == nil {
		s.lastErr = rawErr
	}
	if rawSum, err := s.db.GetScanMetadata(ctx, "last_scan_summary"); err == nil && rawSum != "" {
		var sum ScanSummary
		if jsonErr := json.Unmarshal([]byte(rawSum), &sum); jsonErr == nil {
			s.lastSum = &sum
		}
	}
}

func (s *Scanner) enrichSeasonItem(ctx context.Context, item jellyfin.MediaItem, seriesByID map[string]jellyfin.MediaItem) jellyfin.MediaItem {
	if !strings.EqualFold(strings.TrimSpace(item.Type), "Season") || strings.TrimSpace(item.SeriesId) == "" {
		return item
	}
	if parent, ok := seriesByID[item.SeriesId]; ok {
		item.ApplyParentSeries(parent.Name, parent.OriginalTitle, parent.ProviderIds)
		return item
	}
	if dbSeries, err := s.db.GetItem(ctx, item.SeriesId); err == nil && dbSeries != nil {
		item.ApplyParentSeries(dbSeries.Name, dbSeries.OriginalTitle, dbSeries.ProviderIds)
		if item.TMDBID() != "" && strings.TrimSpace(item.SeriesName) != "" {
			return item
		}
	}
	if s.jf != nil {
		if remoteSeries, err := s.jf.GetItem(ctx, item.SeriesId); err == nil && remoteSeries != nil {
			seriesByID[item.SeriesId] = *remoteSeries
			item.ApplyParentSeries(remoteSeries.Name, remoteSeries.OriginalTitle, remoteSeries.ProviderIds)
		}
	}
	return item
}

func buildItemRecord(item jellyfin.MediaItem, mediaDir string, localTrailers []string) database.ItemRecord {
	rec := database.ItemRecord{
		JellyfinID:      item.Id,
		Name:            item.Name,
		OriginalTitle:   item.OriginalTitle,
		Type:            item.Type,
		ProductionYear:  item.ProductionYear,
		DateCreated:     jellyfin.NormalizeTimestamp(item.DateCreated),
		Path:            item.Path,
		MediaDir:        mediaDir,
		SeriesID:        item.SeriesId,
		SeriesName:      item.SeriesName,
		SeasonNumber:    item.IndexNumber,
		ProviderIds:     item.ProviderIds,
		HasLocalTrailer: len(localTrailers) > 0,
		LocalTrailers:   localTrailers,
		LastScannedAt:   time.Now().UTC(),
	}
	for _, rt := range item.RemoteTrailers {
		rec.RemoteTrailers = append(rec.RemoteTrailers, database.RemoteTrailerRecord{
			Name: rt.Name,
			Url:  rt.Url,
		})
	}
	return rec
}

func hasPotentialCandidate(item jellyfin.MediaItem, tmdbEnabled bool) bool {
	if len(candidates.DeduplicateRemoteTrailers(item.RemoteTrailers)) > 0 {
		return true
	}
	if !tmdbEnabled || item.TMDBID() == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(item.Type), "Season") {
		return item.IndexNumber != nil && *item.IndexNumber > 0
	}
	return true
}

func filterOutRemoteKeys(trailers []database.RemoteTrailerRecord, skipKeys map[string]struct{}) []database.RemoteTrailerRecord {
	if len(skipKeys) == 0 || len(trailers) == 0 {
		return trailers
	}
	kept := make([]database.RemoteTrailerRecord, 0, len(trailers))
	for _, rt := range trailers {
		if id, err := candidates.IdentifyTrailer(rt.Url); err == nil {
			if _, skip := skipKeys[id.CanonicalKey]; skip {
				continue
			}
		}
		kept = append(kept, rt)
	}
	return kept
}

func hasNewRemoteTrailer(prev *database.ItemRecord, cur jellyfin.MediaItem) bool {
	if prev == nil {
		return false
	}
	prevKeys := make(map[string]struct{}, len(prev.RemoteTrailers))
	for _, rt := range prev.RemoteTrailers {
		if id, err := candidates.IdentifyTrailer(rt.Url); err == nil {
			prevKeys[id.CanonicalKey] = struct{}{}
		}
	}
	for _, rt := range cur.RemoteTrailers {
		if id, err := candidates.IdentifyTrailer(rt.Url); err == nil {
			if _, seen := prevKeys[id.CanonicalKey]; !seen {
				return true
			}
		}
	}
	return false
}
