package jobs

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/downloader"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/language"
	"github.com/sajadabedi/reeleel/internal/library"
)

// JellyfinClient defines the Jellyfin operations required by the job manager.
type JellyfinClient interface {
	GetItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error)
	RefreshItem(ctx context.Context, itemID string) error
}

const (
	// PriorityBackfill is used for scheduled/startup/backfill scans (still sorted newest DateCreated first).
	PriorityBackfill = 0
	// PriorityHigh elevates manual API downloads and newly added webhook items ahead of backfill items.
	PriorityHigh = 100

	youtubeBackoffMetadataKey = "youtube_backoff_state"
)

var errYouTubeCooldownActive = errors.New("youtube cooldown active")

type persistedYouTubeBackoff struct {
	Blocked              bool       `json:"blocked"`
	Reason               string     `json:"reason,omitempty"`
	BlockedAt            *time.Time `json:"blocked_at,omitempty"`
	CooldownUntil        *time.Time `json:"cooldown_until,omitempty"`
	Streak               int        `json:"streak"`
	LastError            string     `json:"last_error,omitempty"`
	JSRuntimeFingerprint string     `json:"js_runtime_fingerprint,omitempty"`
	CookiesFingerprint   string     `json:"cookies_fingerprint,omitempty"`
}

// EnqueueRequest captures parameters for queuing a trailer download job.
type EnqueueRequest struct {
	ItemID          string
	ItemName        string
	ItemType        string
	ItemDateCreated string
	Priority        int
	CandidateURL    string
	VideoID         string
	TrailerKey      string
	TrailerName     string
	DownloadMode    string
	Force           bool
	MaxHeight       int
	Languages       []string
	StrictLanguage  *bool
	Source          string
}

// RuntimeStatus reports live worker and cooldown status.
type RuntimeStatus struct {
	Workers            int        `json:"workers"`
	ActiveJobs         int        `json:"active_jobs"`
	RateLimitStreak    int        `json:"rate_limit_streak"`
	CooldownUntil      *time.Time `json:"cooldown_until,omitempty"`
	YouTubeBlocked     bool       `json:"youtube_blocked"`
	YouTubeBlockReason string     `json:"youtube_block_reason,omitempty"`
	YouTubeBlockedAt   *time.Time `json:"youtube_blocked_at,omitempty"`
	YouTubeLastError   string     `json:"youtube_last_error,omitempty"`
}

// Manager schedules and executes trailer download jobs persisted in SQLite.
type Manager struct {
	cfg                  config.Config
	db                   *database.DB
	jf                   JellyfinClient
	discoverer           *candidates.Discoverer
	downloader           *downloader.Downloader
	redactor             *config.Redactor
	logger               *slog.Logger
	retry                RetryPolicy
	pollEvery            time.Duration
	nowFn                func() time.Time
	jsRuntimeFingerprint string

	notifyCh chan struct{}

	persistMu sync.Mutex

	mu                   sync.Mutex
	started              bool
	cancelAll            context.CancelFunc
	wg                   sync.WaitGroup
	activeCancels        map[string]context.CancelFunc
	lastYouTubeDL        time.Time
	cooldownUntil        time.Time
	rateLimitStreak      int
	youtubeBlocked       bool
	youtubeBlockReason   string
	youtubeBlockedAt     time.Time
	youtubeLastError     string
	youtubeProbeInFlight bool
	blockedCookiesFP     string
	lastCookiesCheck     time.Time
}

// ManagerOptions customizes Manager dependencies and testing hooks.
type ManagerOptions struct {
	Config               config.Config
	DB                   *database.DB
	Jellyfin             JellyfinClient
	Discoverer           *candidates.Discoverer
	Downloader           *downloader.Downloader
	Redactor             *config.Redactor
	Logger               *slog.Logger
	RetryPolicy          *RetryPolicy
	PollEvery            time.Duration
	NowFunc              func() time.Time
	JSRuntimeFingerprint string
}

// NewManager creates a download job Manager.
func NewManager(opts ManagerOptions) *Manager {
	policy := DefaultRetryPolicy()
	if opts.RetryPolicy != nil {
		policy = *opts.RetryPolicy
	}
	pollEvery := opts.PollEvery
	if pollEvery <= 0 {
		pollEvery = 2 * time.Second
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	redactor := opts.Redactor
	if redactor == nil {
		redactor = opts.Config.NewRedactor()
	}

	return &Manager{
		cfg:                  opts.Config,
		db:                   opts.DB,
		jf:                   opts.Jellyfin,
		discoverer:           opts.Discoverer,
		downloader:           opts.Downloader,
		redactor:             redactor,
		logger:               logger,
		retry:                policy,
		pollEvery:            pollEvery,
		nowFn:                nowFn,
		jsRuntimeFingerprint: opts.JSRuntimeFingerprint,
		notifyCh:             make(chan struct{}, 1),
		activeCancels:        make(map[string]context.CancelFunc),
	}
}

// Start recovers interrupted jobs, cleans orphaned staging files, and launches worker goroutines.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.cancelAll = cancel
	m.started = true
	m.mu.Unlock()

	recovered, err := m.db.RecoverInterruptedJobs(runCtx)
	if err != nil {
		cancel()
		return fmt.Errorf("recover interrupted jobs: %w", err)
	}
	for _, job := range recovered {
		if item, itemErr := m.db.GetItem(runCtx, job.JellyfinItemID); itemErr == nil && item.MediaDir != "" {
			trailerDir := filepath.Join(item.MediaDir, m.cfg.TrailerDirName)
			downloader.CleanupJobTempFiles(trailerDir, job.ID)
		}
		m.logger.Info("recovered interrupted job", "job_id", job.ID, "item_id", job.JellyfinItemID)
	}

	m.loadPersistedBackoff(runCtx)

	workers := m.cfg.Concurrency
	if workers < 1 {
		workers = 1
	}
	for i := 0; i < workers; i++ {
		m.wg.Add(1)
		go m.workerLoop(runCtx, i+1)
	}
	m.wake()
	return nil
}

// Shutdown stops workers gracefully and waits up to ctx deadline.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	cancel := m.cancelAll
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Enqueue validates and persists a download job, rejecting duplicates for active items.
func (m *Manager) Enqueue(ctx context.Context, req EnqueueRequest) (database.JobRecord, error) {
	if strings.TrimSpace(req.ItemID) == "" {
		return database.JobRecord{}, fmt.Errorf("item ID is required")
	}

	candidateURL := strings.TrimSpace(req.CandidateURL)
	videoID := strings.TrimSpace(req.VideoID)
	trailerKey := strings.TrimSpace(req.TrailerKey)
	if candidateURL != "" {
		id, err := candidates.IdentifyTrailer(candidateURL)
		if err != nil {
			return database.JobRecord{}, err
		}
		candidateURL = id.NormalizedURL
		videoID = id.YouTubeID
		if trailerKey == "" {
			trailerKey = id.CanonicalKey
		}
	} else if videoID != "" {
		id, err := candidates.IdentifyTrailer(videoID)
		if err != nil {
			return database.JobRecord{}, err
		}
		candidateURL = id.NormalizedURL
		videoID = id.YouTubeID
		if trailerKey == "" {
			trailerKey = id.CanonicalKey
		}
	}

	downloadMode := strings.ToLower(strings.TrimSpace(req.DownloadMode))
	if downloadMode == "" {
		downloadMode = m.cfg.EffectiveTrailerDownloadMode()
	}
	if downloadMode != config.TrailerDownloadModeAll && downloadMode != config.TrailerDownloadModeBest {
		return database.JobRecord{}, fmt.Errorf("trailer_download_mode must be one of all, best; got %q", downloadMode)
	}

	maxHeight := req.MaxHeight
	if maxHeight == 0 {
		maxHeight = m.cfg.MaxHeight
	}
	if maxHeight != 720 && maxHeight != 1080 {
		return database.JobRecord{}, fmt.Errorf("max_height must be 720 or 1080, got %d", maxHeight)
	}

	priority := req.Priority
	if priority == 0 && (req.Source == "manual" || req.Source == "webhook") {
		priority = PriorityHigh
	}
	itemDateCreated := jellyfin.NormalizeTimestamp(req.ItemDateCreated)

	var langs []string
	if len(req.Languages) > 0 {
		var langErr error
		langs, langErr = language.NormalizeConfigList(req.Languages)
		if langErr != nil {
			return database.JobRecord{}, langErr
		}
	} else if len(m.cfg.TrailerLanguages) > 0 {
		langs = append([]string(nil), m.cfg.TrailerLanguages...)
	} else {
		langs = language.DefaultLanguages()
	}
	strict := m.cfg.TrailerLanguageStrict
	if req.StrictLanguage != nil {
		strict = *req.StrictLanguage
	}

	rec := database.JobRecord{
		ID:              newJobID(),
		JellyfinItemID:  req.ItemID,
		ItemName:        req.ItemName,
		ItemType:        req.ItemType,
		Priority:        priority,
		ItemDateCreated: itemDateCreated,
		CandidateURL:    candidateURL,
		YouTubeVideoID:  videoID,
		TrailerKey:      trailerKey,
		TrailerName:     strings.TrimSpace(req.TrailerName),
		DownloadMode:    downloadMode,
		State:           database.JobStateQueued,
		Force:           req.Force,
		MaxHeight:       maxHeight,
		Languages:       langs,
		StrictLanguage:  strict,
		MaxAttempts:     m.retry.TransientMaxAttempts,
		NextAttemptAt:   m.nowFn(),
		Source:          req.Source,
	}

	created, err := m.db.CreateJob(ctx, rec)
	if err != nil {
		return database.JobRecord{}, err
	}
	m.wake()
	return created, nil
}

// Cancel marks a job cancelled in SQLite and aborts active execution if running.
func (m *Manager) Cancel(ctx context.Context, jobID string) (*database.JobRecord, error) {
	rec, err := m.db.CancelJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	cancelFn := m.activeCancels[jobID]
	m.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	return rec, nil
}

// Status returns a live snapshot of worker activity and YouTube rate-limit/bot-block status.
func (m *Manager) Status() RuntimeStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	var cooldown *time.Time
	now := m.nowFn()
	if !m.cooldownUntil.IsZero() && m.cooldownUntil.After(now) {
		t := m.cooldownUntil
		cooldown = &t
	}
	var blockedAt *time.Time
	if !m.youtubeBlockedAt.IsZero() {
		t := m.youtubeBlockedAt
		blockedAt = &t
	}
	return RuntimeStatus{
		Workers:            m.cfg.Concurrency,
		ActiveJobs:         len(m.activeCancels),
		RateLimitStreak:    m.rateLimitStreak,
		CooldownUntil:      cooldown,
		YouTubeBlocked:     m.youtubeBlocked,
		YouTubeBlockReason: m.youtubeBlockReason,
		YouTubeBlockedAt:   blockedAt,
		YouTubeLastError:   m.youtubeLastError,
	}
}

// ResumeYouTube clears any active YouTube bot-block or cooldown, releases deferred jobs, and wakes workers.
func (m *Manager) ResumeYouTube(ctx context.Context) RuntimeStatus {
	m.clearBackoff(ctx, "")
	m.logger.Info("youtube backoff cleared manually; resuming queued jobs")
	return m.Status()
}

func (m *Manager) clearBackoff(ctx context.Context, cookiesFP string) {
	now := m.nowFn()
	m.persistMu.Lock()
	m.mu.Lock()
	m.youtubeBlocked = false
	m.youtubeBlockReason = ""
	m.youtubeBlockedAt = time.Time{}
	m.youtubeLastError = ""
	m.rateLimitStreak = 0
	m.cooldownUntil = time.Time{}
	m.blockedCookiesFP = cookiesFP
	st := m.backoffSnapshotLocked(false)
	m.mu.Unlock()

	m.writeBackoffMetadata(ctx, st)
	if err := m.db.ReleaseDeferredYouTubeJobs(ctx, now); err != nil && ctx.Err() == nil {
		m.logger.Warn("failed releasing deferred youtube jobs", "err", m.redactor.Error(err))
	}
	m.persistMu.Unlock()
	m.wake()
}

func (m *Manager) wake() {
	select {
	case m.notifyCh <- struct{}{}:
	default:
	}
}

func (m *Manager) workerLoop(ctx context.Context, workerID int) {
	defer m.wg.Done()

	ticker := time.NewTicker(m.pollEvery)
	defer ticker.Stop()

	for {
		if ctx.Err() != nil {
			return
		}

		m.maybeClearOnCookiesChange(ctx)

		now := m.nowFn()
		skipYouTube, isCanary := m.acquireClaimMode(now)

		var (
			job *database.JobRecord
			err error
		)
		if skipYouTube {
			job, err = m.db.ClaimNextReadyNonYouTubeJob(ctx, now)
		} else {
			job, err = m.db.ClaimNextReadyJob(ctx, now)
		}

		if isCanary && (err != nil || job == nil || !isJobYouTubeCandidate(*job)) {
			m.mu.Lock()
			m.youtubeProbeInFlight = false
			m.mu.Unlock()
			isCanary = false
		}
		if err == nil && job != nil {
			m.executeJob(ctx, workerID, *job, isCanary)
			continue
		}
		if err != nil && !errors.Is(err, database.ErrNotFound) && ctx.Err() == nil {
			m.logger.Error("failed claiming next job", "worker", workerID, "err", m.redactor.Error(err))
		}

		select {
		case <-ctx.Done():
			return
		case <-m.notifyCh:
		case <-ticker.C:
		}
	}
}

func (m *Manager) acquireClaimMode(now time.Time) (skipYouTube, isCanary bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if (!m.cooldownUntil.IsZero() && m.cooldownUntil.After(now)) || m.youtubeProbeInFlight {
		return true, false
	}
	if m.youtubeBlocked || m.rateLimitStreak > 0 {
		m.youtubeProbeInFlight = true
		return false, true
	}
	return false, false
}

func (m *Manager) executeJob(parentCtx context.Context, workerID int, job database.JobRecord, isCanary bool) {
	jobCtx, cancelJob := context.WithCancel(parentCtx)
	m.mu.Lock()
	m.activeCancels[job.ID] = cancelJob
	m.mu.Unlock()
	defer func() {
		cancelJob()
		wakeWorkers := false
		m.mu.Lock()
		delete(m.activeCancels, job.ID)
		if isCanary {
			m.youtubeProbeInFlight = false
			if !m.youtubeBlocked && m.cooldownUntil.IsZero() {
				wakeWorkers = true
			}
		}
		m.mu.Unlock()
		if wakeWorkers {
			m.wake()
		}
	}()

	log := m.logger.With("worker", workerID, "job_id", job.ID, "item_id", job.JellyfinItemID, "item", job.ItemName)

	// Guard against immediate cancel race before worker started running.
	if current, err := m.db.GetJob(jobCtx, job.ID); err == nil && current.State == database.JobStateCancelled {
		return
	}

	itemRec, jfItem, mediaDir, err := m.resolveItemAndDir(jobCtx, job.JellyfinItemID)
	if err != nil {
		m.handleJobFailure(parentCtx, job, err, "")
		return
	}

	downloadMode := strings.ToLower(strings.TrimSpace(job.DownloadMode))
	if downloadMode == "" {
		downloadMode = m.cfg.EffectiveTrailerDownloadMode()
	}
	allowMultiple := downloadMode == config.TrailerDownloadModeAll

	// Re-check local trailers and reconcile DB provenance with disk state.
	existing, detectErr := library.DetectLocalTrailers(mediaDir, m.cfg.TrailerDirName)
	if detectErr != nil {
		m.handleJobFailure(parentCtx, job, detectErr, "")
		return
	}
	localIdx, rErr := ReconcileDownloadedTrailers(jobCtx, m.db, itemRec.JellyfinID, existing)
	if rErr != nil {
		m.handleJobFailure(parentCtx, job, rErr, "")
		return
	}
	if len(existing) > 0 && !job.Force {
		if !allowMultiple || job.CandidateURL == "" {
			_ = m.db.UpdateItemLocalTrailers(jobCtx, itemRec.JellyfinID, existing)
			if err := m.db.UpdateJobState(jobCtx, job.ID, database.JobStateCompleted, "", "", existing[0]); err != nil {
				log.Warn("failed marking job completed for existing trailer", "err", m.redactor.Error(err))
			} else {
				log.Info("skipped download because local trailer already exists", "path", existing[0])
			}
			return
		}
		if explicitID, idErr := candidates.IdentifyTrailer(job.CandidateURL); idErr == nil {
			if matchedPath, found := localIdx.Find(explicitID); found {
				_ = m.db.UpdateItemLocalTrailers(jobCtx, itemRec.JellyfinID, existing)
				if err := m.db.UpdateJobState(jobCtx, job.ID, database.JobStateCompleted, explicitID.NormalizedURL, explicitID.YouTubeID, matchedPath); err != nil {
					log.Warn("failed marking job completed for existing trailer", "err", m.redactor.Error(err))
				} else {
					log.Info("skipped download because matching local trailer already exists", "path", matchedPath, "trailer_key", explicitID.CanonicalKey)
				}
				return
			}
		}
	}

	jobLangs := job.Languages
	jobStrict := job.StrictLanguage
	if len(jobLangs) == 0 {
		jobLangs = m.cfg.TrailerLanguages
		jobStrict = m.cfg.TrailerLanguageStrict
	}

	candidateURL := job.CandidateURL
	videoID := job.YouTubeVideoID
	selectedTitle := job.TrailerName
	var audioLangs []string
	var strictAudio bool
	var downloadedLang string
	if candidateURL == "" {
		if m.discoverer == nil {
			m.handleJobFailure(parentCtx, job, candidates.ErrNoSuitableCandidate, "")
			return
		}
		discRes, discErr := m.discoverer.DiscoverWithOptions(jobCtx, jfItem, candidates.DiscoverOptions{
			Languages:           jobLangs,
			StrictLanguage:      &jobStrict,
			TrailerDownloadMode: downloadMode,
			BeforeProbe: func(_ context.Context, rawURL string) error {
				if candidates.IsYouTubeURL(rawURL) && !isCanary {
					if blocked, _, _ := m.youtubeCooldownState(); blocked {
						return errYouTubeCooldownActive
					}
				}
				return nil
			},
		})
		if discErr != nil {
			m.handleJobFailure(parentCtx, job, discErr, "")
			return
		}
		best, selErr := candidates.SelectBest(discRes.Candidates)
		if selErr != nil {
			if errors.Is(selErr, candidates.ErrNoSuitableCandidate) && discRes.YouTubeError != nil {
				m.handleJobFailure(parentCtx, job, discRes.YouTubeError, discRes.YouTubeError.Error())
				return
			}
			m.handleJobFailure(parentCtx, job, selErr, "")
			return
		}
		candidateURL = best.URL
		videoID = best.VideoID
		if videoID == "" {
			if extracted, ok := candidates.ExtractYouTubeID(candidateURL); ok {
				videoID = extracted
			}
		}
		if selectedTitle == "" {
			selectedTitle = cmp.Or(best.Title, best.RemoteName)
		}
		audioLangs = append([]string{best.SelectedAudioLanguage, best.MatchedLanguage}, discRes.ResolvedLanguages...)
		strictAudio = jobStrict && best.MatchedLanguageSource == candidates.LanguageSourceAudioTrack
		downloadedLang = cmp.Or(best.MatchedLanguage, best.Language, best.TMDBLanguage)
	} else {
		if m.discoverer != nil {
			resolved, _, _ := m.discoverer.ResolveLanguages(jobCtx, jfItem, jobLangs)
			audioLangs = resolved
		} else {
			audioLangs = language.ResolvePreferences(jobLangs, jfItem.PrimaryAudioLanguage())
		}
	}

	trailerID, idErr := candidates.IdentifyTrailer(candidateURL)
	if idErr != nil {
		m.handleJobFailure(parentCtx, job, idErr, "")
		return
	}
	candidateURL = trailerID.NormalizedURL
	if videoID == "" {
		videoID = trailerID.YouTubeID
	}
	job.CandidateURL = candidateURL
	job.YouTubeVideoID = videoID
	job.TrailerKey = trailerID.CanonicalKey
	targetFilename := library.BuildTrailerFilename(m.cfg.TrailerFilename, selectedTitle, trailerID.FileToken, allowMultiple)

	isYT := candidates.IsYouTubeURL(candidateURL)
	if isYT {
		if !isCanary {
			if blocked, _, _ := m.youtubeCooldownState(); blocked {
				m.handleJobFailure(parentCtx, job, errYouTubeCooldownActive, "")
				return
			}
		}
		if err := m.waitYouTubePacing(jobCtx, isCanary); err != nil {
			m.handleJobFailure(parentCtx, job, err, "")
			return
		}
	}

	if err := m.db.UpdateJobState(jobCtx, job.ID, database.JobStateDownloading, candidateURL, videoID, ""); err != nil {
		m.handleJobFailure(parentCtx, job, err, "")
		return
	}

	dlReq := downloader.DownloadRequest{
		JobID:               job.ID,
		CandidateURL:        candidateURL,
		MediaRoot:           m.cfg.MediaPath,
		MediaDir:            mediaDir,
		TrailerDirName:      m.cfg.TrailerDirName,
		TrailerFilename:     targetFilename,
		AllowMultiple:       allowMultiple,
		TrailerToken:        trailerID.FileToken,
		MaxHeight:           job.MaxHeight,
		AudioLanguages:      audioLangs,
		StrictAudioLanguage: strictAudio,
		Force:               job.Force,
		CookiesFile:         m.cfg.CookiesFile,
		FileMode:            m.cfg.FileMode,
		SkipChmod:           m.cfg.FileModeDisabled,
		CommandTimeout:      m.cfg.CommandTimeout,
		ProbeTimeout:        m.cfg.ProbeTimeout,
	}

	staged, err := m.downloader.Stage(jobCtx, dlReq)
	if isYT {
		m.mu.Lock()
		m.lastYouTubeDL = m.nowFn()
		m.mu.Unlock()
	}
	if err != nil {
		m.handleJobFailure(parentCtx, job, err, err.Error())
		return
	}

	if err := m.db.UpdateJobState(jobCtx, job.ID, database.JobStateValidating, candidateURL, videoID, ""); err != nil {
		downloader.CleanupJobTempFiles(staged.TrailerDir, job.ID)
		m.handleJobFailure(parentCtx, job, err, "")
		return
	}

	oldPath, hadOld := localIdx.Find(trailerID)
	res, err := m.downloader.ValidateAndCommit(jobCtx, dlReq, staged)
	if err != nil {
		if errors.Is(err, downloader.ErrLocalTrailerExists) {
			if latest, dErr := library.DetectLocalTrailers(mediaDir, m.cfg.TrailerDirName); dErr == nil && len(latest) > 0 {
				matchedPath := latest[0]
				if allowMultiple {
					if reconciled, rErr := ReconcileDownloadedTrailers(jobCtx, m.db, itemRec.JellyfinID, latest); rErr == nil {
						if p, ok := reconciled.Find(trailerID); ok {
							matchedPath = p
						}
					}
					for _, p := range latest {
						if filepath.Base(p) == targetFilename {
							matchedPath = p
							break
						}
					}
				}
				_ = m.db.UpdateItemLocalTrailers(jobCtx, itemRec.JellyfinID, latest)
				_ = m.db.UpdateJobState(jobCtx, job.ID, database.JobStateCompleted, candidateURL, videoID, matchedPath)
				log.Info("local trailer appeared during job; preserved existing file", "path", matchedPath)
				return
			}
		}
		m.handleJobFailure(parentCtx, job, err, err.Error())
		return
	}

	if isYT {
		m.mu.Lock()
		hadBackoff := m.rateLimitStreak > 0 || m.youtubeBlocked || !m.cooldownUntil.IsZero()
		m.mu.Unlock()
		if hadBackoff {
			m.clearBackoff(parentCtx, "")
			log.Info("youtube downloads recovered; cleared backoff state")
		}
	}

	if job.Force && allowMultiple && hadOld && filepath.Clean(oldPath) != filepath.Clean(res.FinalPath) {
		if isSafeRegularFileInDir(mediaDir, oldPath) {
			if rmErr := os.Remove(oldPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				log.Warn("failed to remove superseded trailer file", "path", oldPath, "err", rmErr)
			}
		}
		_ = m.db.DeleteDownloadedTrailersByPath(jobCtx, itemRec.JellyfinID, oldPath)
	}

	if err := m.db.UpdateJobState(jobCtx, job.ID, database.JobStateRefreshing, candidateURL, videoID, res.FinalPath); err != nil {
		log.Warn("failed updating state to refreshing", "err", m.redactor.Error(err))
	}

	if m.jf != nil {
		if refreshErr := m.refreshWithSingleRetry(jobCtx, itemRec.JellyfinID); refreshErr != nil {
			log.Warn("media server item refresh failed after validated trailer placement", "server", m.cfg.ServerType(), "err", m.redactor.Error(refreshErr))
		}
	}

	_ = m.db.UpsertDownloadedTrailer(jobCtx, database.DownloadedTrailerRecord{
		JellyfinItemID:  itemRec.JellyfinID,
		TrailerKey:      trailerID.CanonicalKey,
		Provider:        trailerID.Provider,
		VideoID:         trailerID.VideoID,
		YouTubeVideoID:  videoID,
		CandidateURL:    candidateURL,
		TrailerName:     selectedTitle,
		FinalMediaPath:  res.FinalPath,
		Language:        cmp.Or(downloadedLang, res.AudioLanguage),
		Width:           res.Width,
		Height:          res.Height,
		DurationSeconds: res.DurationSeconds,
		VideoCodec:      res.VideoCodec,
		AudioCodec:      res.AudioCodec,
		SizeBytes:       res.SizeBytes,
		DownloadedAt:    m.nowFn(),
	})

	trailers, _ := library.DetectLocalTrailers(mediaDir, m.cfg.TrailerDirName)
	if len(trailers) == 0 {
		trailers = []string{res.FinalPath}
	}
	_ = m.db.UpdateItemLocalTrailers(jobCtx, itemRec.JellyfinID, trailers)

	if err := m.db.UpdateJobState(jobCtx, job.ID, database.JobStateCompleted, candidateURL, videoID, res.FinalPath); err != nil {
		log.Error("failed marking job completed", "err", m.redactor.Error(err))
		return
	}
	log.Info("trailer download completed", "path", res.FinalPath, "resolution", fmt.Sprintf("%dx%d", res.Width, res.Height))
}

func (m *Manager) resolveItemAndDir(ctx context.Context, itemID string) (database.ItemRecord, jellyfin.MediaItem, string, error) {
	var rec database.ItemRecord
	var jfItem jellyfin.MediaItem
	haveDB := false

	if dbItem, err := m.db.GetItem(ctx, itemID); err == nil {
		rec = *dbItem
		haveDB = true
		jfItem = itemRecordToJellyfin(rec)
	}

	if m.jf != nil {
		if remoteItem, err := m.jf.GetItem(ctx, itemID); err == nil && remoteItem != nil {
			jfItem = *remoteItem
			if !haveDB {
				rec = database.ItemRecord{
					JellyfinID:     remoteItem.Id,
					Name:           remoteItem.Name,
					OriginalTitle:  remoteItem.OriginalTitle,
					Type:           remoteItem.Type,
					ProductionYear: remoteItem.ProductionYear,
					Path:           remoteItem.Path,
					SeriesID:       remoteItem.SeriesId,
					SeriesName:     remoteItem.SeriesName,
					SeasonNumber:   remoteItem.IndexNumber,
					ProviderIds:    remoteItem.ProviderIds,
				}
			} else {
				rec.Name = remoteItem.Name
				rec.OriginalTitle = remoteItem.OriginalTitle
				rec.Path = remoteItem.Path
				rec.SeriesID = remoteItem.SeriesId
				rec.SeriesName = remoteItem.SeriesName
				rec.SeasonNumber = remoteItem.IndexNumber
				rec.ProviderIds = remoteItem.ProviderIds
				rec.RemoteTrailers = nil
			}
			for _, rt := range remoteItem.RemoteTrailers {
				rec.RemoteTrailers = append(rec.RemoteTrailers, database.RemoteTrailerRecord{Name: rt.Name, Url: rt.Url})
			}
		} else if !haveDB {
			return database.ItemRecord{}, jellyfin.MediaItem{}, "", err
		}
	} else if !haveDB {
		return database.ItemRecord{}, jellyfin.MediaItem{}, "", database.ErrNotFound
	}

	if strings.EqualFold(strings.TrimSpace(jfItem.Type), "Season") && strings.TrimSpace(jfItem.SeriesId) != "" {
		if m.jf != nil {
			if parent, jfErr := m.jf.GetItem(ctx, jfItem.SeriesId); jfErr == nil && parent != nil {
				jfItem.ApplyParentSeries(parent.Name, parent.OriginalTitle, parent.ProviderIds)
			}
		}
		if len(jfItem.SeriesProviderIds) == 0 || strings.TrimSpace(jfItem.SeriesName) == "" {
			if dbParent, dbErr := m.db.GetItem(ctx, jfItem.SeriesId); dbErr == nil && dbParent != nil {
				jfItem.ApplyParentSeries(dbParent.Name, dbParent.OriginalTitle, dbParent.ProviderIds)
			}
		}
	}

	mediaDir, err := m.cfg.MediaPathMappings.ResolveMediaDir(m.cfg.MediaPath, rec.Type, rec.Path)
	if err != nil {
		return database.ItemRecord{}, jellyfin.MediaItem{}, "", err
	}
	rec.MediaDir = mediaDir
	return rec, jfItem, mediaDir, nil
}

func (m *Manager) waitYouTubePacing(ctx context.Context, isCanary bool) error {
	for {
		now := m.nowFn()
		m.mu.Lock()
		if !isCanary && !m.cooldownUntil.IsZero() && m.cooldownUntil.After(now) {
			m.mu.Unlock()
			return errYouTubeCooldownActive
		}
		var waitUntil time.Time
		if m.cfg.DownloadDelay > 0 && !m.lastYouTubeDL.IsZero() {
			waitUntil = m.lastYouTubeDL.Add(m.cfg.DownloadDelay)
		}
		m.mu.Unlock()

		if waitUntil.IsZero() || !waitUntil.After(now) {
			return nil
		}
		delay := waitUntil.Sub(now)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *Manager) refreshWithSingleRetry(ctx context.Context, itemID string) error {
	err := m.jf.RefreshItem(ctx, itemID)
	if err == nil {
		return nil
	}
	timer := time.NewTimer(2 * time.Second)
	select {
	case <-ctx.Done():
		timer.Stop()
		return err
	case <-timer.C:
	}
	return m.jf.RefreshItem(ctx, itemID)
}

func (m *Manager) handleJobFailure(parentCtx context.Context, job database.JobRecord, err error, stderr string) {
	if parentCtx.Err() != nil {
		// Service shutting down: leave row non-terminal so next boot recovers it cleanly.
		return
	}
	if current, dbErr := m.db.GetJob(parentCtx, job.ID); dbErr == nil && current.State == database.JobStateCancelled {
		return
	}

	now := m.nowFn()
	if errors.Is(err, errYouTubeCooldownActive) {
		_, until, reason := m.youtubeCooldownState()
		if until.IsZero() || !until.After(now) {
			until = now.Add(m.pollEvery)
		}
		if reason == "" {
			reason = string(downloader.ErrorClassRateLimited)
		}
		if requeueErr := m.db.RequeueJobDeferred(parentCtx, job.ID, until, "deferred while youtube cooldown is active", reason); requeueErr != nil {
			m.logger.Error("failed deferring job during youtube cooldown", "job_id", job.ID, "err", m.redactor.Error(requeueErr))
		} else {
			m.logger.Info("deferred job while youtube cooldown is active", "job_id", job.ID, "next_attempt_at", until, "reason", reason)
		}
		return
	}

	redactedMsg := m.redactor.Error(err)
	class := downloader.ClassifyError(err, stderr)
	if errors.Is(err, candidates.ErrYouTubeBotBlocked) {
		class = downloader.ErrorClassBotBlocked
	} else if errors.Is(err, candidates.ErrYouTubeRateLimited) {
		class = downloader.ErrorClassRateLimited
	} else if errors.Is(err, candidates.ErrNoSuitableCandidate) || errors.Is(err, candidates.ErrInvalidCandidateURL) || errors.Is(err, jellyfin.ErrNotFound) {
		class = downloader.ErrorClassPermanent
	}

	if class == downloader.ErrorClassBotBlocked && isJobYouTubeCandidate(job) {
		m.persistMu.Lock()
		m.mu.Lock()
		m.rateLimitStreak++
		cd := m.retry.BotBlockCooldown(m.rateLimitStreak)
		until := now.Add(cd)
		if until.After(m.cooldownUntil) {
			m.cooldownUntil = until
		} else {
			until = m.cooldownUntil
		}
		m.youtubeBlockReason = string(downloader.ErrorClassBotBlocked)
		if m.youtubeBlockedAt.IsZero() {
			m.youtubeBlockedAt = now
		}
		m.youtubeLastError = redactedMsg
		m.blockedCookiesFP = cookiesFingerprint(m.cfg.CookiesFile)
		m.lastCookiesCheck = now
		streak := m.rateLimitStreak
		st := m.backoffSnapshotLocked(true)
		m.mu.Unlock()

		if requeueErr := m.db.RequeueJobDeferred(parentCtx, job.ID, until, redactedMsg, string(class)); requeueErr != nil {
			m.logger.Error("failed deferring bot-blocked job", "job_id", job.ID, "err", m.redactor.Error(requeueErr))
		}
		m.writeBackoffMetadata(parentCtx, st)

		m.mu.Lock()
		m.youtubeBlocked = true
		m.mu.Unlock()
		m.persistMu.Unlock()

		m.logger.Warn("youtube bot check detected; pausing youtube queue", "cooldown", cd.String(), "streak", streak, "job_id", job.ID)
		return
	}

	var minNextAt time.Time
	if class == downloader.ErrorClassRateLimited && isJobYouTubeCandidate(job) {
		m.persistMu.Lock()
		m.mu.Lock()
		m.rateLimitStreak++
		cd := RateLimitCooldown(m.rateLimitStreak)
		until := now.Add(cd)
		if until.After(m.cooldownUntil) {
			m.cooldownUntil = until
		} else {
			until = m.cooldownUntil
		}
		m.youtubeLastError = redactedMsg
		m.blockedCookiesFP = cookiesFingerprint(m.cfg.CookiesFile)
		m.lastCookiesCheck = now
		st := m.backoffSnapshotLocked(m.youtubeBlocked)
		m.mu.Unlock()

		m.writeBackoffMetadata(parentCtx, st)
		m.persistMu.Unlock()

		m.logger.Warn("youtube rate limit detected; activating cooldown", "cooldown", cd.String(), "job_id", job.ID)
		minNextAt = until
	}

	decision := m.retry.Decide(class, job.AttemptCount)
	if decision.Retry {
		nextAt := now.Add(decision.Delay)
		if minNextAt.After(nextAt) {
			nextAt = minNextAt
		}
		if requeueErr := m.db.RequeueJobWithBackoff(parentCtx, job.ID, nextAt, decision.MaxAttempts, redactedMsg, string(class)); requeueErr != nil {
			m.logger.Error("failed requeuing job", "job_id", job.ID, "err", m.redactor.Error(requeueErr))
		} else {
			m.logger.Warn("scheduled job retry", "job_id", job.ID, "attempt", job.AttemptCount, "class", class, "next_attempt_at", nextAt)
		}
		return
	}

	if failErr := m.db.FailJob(parentCtx, job.ID, redactedMsg, string(class)); failErr != nil {
		m.logger.Error("failed marking job failed", "job_id", job.ID, "err", m.redactor.Error(failErr))
	} else {
		m.logger.Error("job failed", "job_id", job.ID, "class", class, "err", redactedMsg)
	}
}

func (m *Manager) youtubeCooldownState() (active bool, until time.Time, reason string) {
	now := m.nowFn()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cooldownUntil.IsZero() && m.cooldownUntil.After(now) {
		reason = m.youtubeBlockReason
		if reason == "" {
			reason = string(downloader.ErrorClassRateLimited)
		}
		return true, m.cooldownUntil, reason
	}
	return false, time.Time{}, ""
}

func (m *Manager) loadPersistedBackoff(ctx context.Context) {
	raw, err := m.db.GetScanMetadata(ctx, youtubeBackoffMetadataKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var st persistedYouTubeBackoff
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return
	}
	now := m.nowFn()
	hasFutureCooldown := st.CooldownUntil != nil && st.CooldownUntil.After(now)
	if !st.Blocked && !hasFutureCooldown {
		return
	}

	curCookiesFP := cookiesFingerprint(m.cfg.CookiesFile)
	if st.JSRuntimeFingerprint != m.jsRuntimeFingerprint || st.CookiesFingerprint != curCookiesFP {
		m.clearBackoff(ctx, curCookiesFP)
		m.logger.Info("cleared persisted youtube backoff after runtime or cookies change",
			"prev_runtime", st.JSRuntimeFingerprint,
			"cur_runtime", m.jsRuntimeFingerprint,
		)
		return
	}
	if st.Blocked && st.Reason == string(downloader.ErrorClassBotBlocked) && strings.TrimSpace(st.LastError) != "" &&
		downloader.ClassifyError(errors.New(st.LastError), "") != downloader.ErrorClassBotBlocked {
		m.clearBackoff(ctx, curCookiesFP)
		m.logger.Info("cleared persisted youtube backoff because last error is no longer classified as a bot block",
			"last_error", st.LastError,
		)
		return
	}

	m.mu.Lock()
	m.youtubeBlocked = st.Blocked
	m.youtubeBlockReason = st.Reason
	if st.BlockedAt != nil {
		m.youtubeBlockedAt = *st.BlockedAt
	}
	if st.CooldownUntil != nil {
		m.cooldownUntil = *st.CooldownUntil
	}
	m.rateLimitStreak = st.Streak
	m.youtubeLastError = st.LastError
	m.blockedCookiesFP = st.CookiesFingerprint
	m.lastCookiesCheck = now
	m.mu.Unlock()

	m.logger.Warn("restored persisted youtube backoff state",
		"blocked", st.Blocked,
		"reason", st.Reason,
		"streak", st.Streak,
		"cooldown_until", st.CooldownUntil,
	)
}

func (m *Manager) backoffSnapshotLocked(blocked bool) persistedYouTubeBackoff {
	st := persistedYouTubeBackoff{
		Blocked:              blocked,
		Reason:               m.youtubeBlockReason,
		Streak:               m.rateLimitStreak,
		LastError:            m.youtubeLastError,
		JSRuntimeFingerprint: m.jsRuntimeFingerprint,
		CookiesFingerprint:   m.blockedCookiesFP,
	}
	if !m.youtubeBlockedAt.IsZero() {
		t := m.youtubeBlockedAt
		st.BlockedAt = &t
	}
	if !m.cooldownUntil.IsZero() {
		t := m.cooldownUntil
		st.CooldownUntil = &t
	}
	return st
}

func (m *Manager) writeBackoffMetadata(ctx context.Context, st persistedYouTubeBackoff) {
	encoded, err := json.Marshal(st)
	if err != nil {
		return
	}
	if err := m.db.SetScanMetadata(ctx, youtubeBackoffMetadataKey, string(encoded)); err != nil && ctx.Err() == nil {
		m.logger.Warn("failed persisting youtube backoff state", "err", m.redactor.Error(err))
	}
}

func (m *Manager) maybeClearOnCookiesChange(ctx context.Context) {
	if strings.TrimSpace(m.cfg.CookiesFile) == "" {
		return
	}
	now := m.nowFn()
	checkEvery := m.pollEvery
	if checkEvery > 2*time.Second {
		checkEvery = 2 * time.Second
	}

	m.mu.Lock()
	active := m.youtubeBlocked || m.rateLimitStreak > 0 || (!m.cooldownUntil.IsZero() && m.cooldownUntil.After(now))
	if !active || (!m.lastCookiesCheck.IsZero() && now.Sub(m.lastCookiesCheck) < checkEvery) {
		m.mu.Unlock()
		return
	}
	m.lastCookiesCheck = now
	prevFP := m.blockedCookiesFP
	m.mu.Unlock()

	curFP := cookiesFingerprint(m.cfg.CookiesFile)
	if curFP == prevFP {
		return
	}

	m.clearBackoff(ctx, curFP)
	m.logger.Info("detected cookies file change; clearing youtube backoff")
}

func cookiesFingerprint(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	info, err := os.Stat(trimmed)
	if err != nil || info.IsDir() {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

func isJobYouTubeCandidate(job database.JobRecord) bool {
	if strings.TrimSpace(job.CandidateURL) == "" {
		return true
	}
	if strings.TrimSpace(job.YouTubeVideoID) != "" {
		return true
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(job.TrailerKey)), "youtube:") {
		return true
	}
	return candidates.IsYouTubeURL(job.CandidateURL)
}

func itemRecordToJellyfin(rec database.ItemRecord) jellyfin.MediaItem {
	out := jellyfin.MediaItem{
		Id:             rec.JellyfinID,
		Name:           rec.Name,
		OriginalTitle:  rec.OriginalTitle,
		Type:           rec.Type,
		ProductionYear: rec.ProductionYear,
		DateCreated:    rec.DateCreated,
		Path:           rec.Path,
		SeriesId:       rec.SeriesID,
		SeriesName:     rec.SeriesName,
		IndexNumber:    rec.SeasonNumber,
		ProviderIds:    rec.ProviderIds,
	}
	for _, rt := range rec.RemoteTrailers {
		out.RemoteTrailers = append(out.RemoteTrailers, jellyfin.RemoteTrailer{Name: rt.Name, Url: rt.Url})
	}
	return out
}

func newJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "job_" + hex.EncodeToString(b[:])
}

func isSafeRegularFileInDir(mediaDir, target string) bool {
	cleanBase := filepath.Clean(strings.TrimSpace(mediaDir))
	cleanTarget := filepath.Clean(strings.TrimSpace(target))
	if cleanBase == "." || cleanBase == "" || cleanTarget == "." || cleanTarget == "" {
		return false
	}
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	info, err := os.Lstat(cleanTarget)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	evalBase, err := filepath.EvalSymlinks(cleanBase)
	if err != nil {
		return false
	}
	evalDir, err := filepath.EvalSymlinks(filepath.Dir(cleanTarget))
	if err != nil {
		return false
	}
	evalRel, err := filepath.Rel(evalBase, evalDir)
	return err == nil && evalRel != ".." && !strings.HasPrefix(evalRel, ".."+string(filepath.Separator))
}
