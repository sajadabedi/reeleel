package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/api"
	"github.com/sajadabedi/reeleel/docs"
	"github.com/sajadabedi/reeleel/internal/candidates"
	"github.com/sajadabedi/reeleel/internal/config"
	"github.com/sajadabedi/reeleel/internal/database"
	"github.com/sajadabedi/reeleel/internal/jellyfin"
	"github.com/sajadabedi/reeleel/internal/jobs"
	"github.com/sajadabedi/reeleel/internal/language"
	"github.com/sajadabedi/reeleel/internal/library"
	"github.com/sajadabedi/reeleel/internal/scanner"
)

type apiErrorEnvelope struct {
	Error apiErrorBody `json:"error"`
}

type apiErrorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        s.cfg.Version,
		"uptime_seconds": time.Since(s.startedAt).Seconds(),
	})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	checks := make(map[string]string)
	ready := true

	if err := s.db.Ping(ctx); err != nil {
		ready = false
		checks["database"] = "error: " + s.redactor.Error(err)
	} else {
		checks["database"] = "ok"
	}

	if info, err := os.Stat(s.cfg.MediaPath); err != nil || !info.IsDir() {
		ready = false
		if err != nil {
			checks["media_path"] = "error: " + s.redactor.Error(err)
		} else {
			checks["media_path"] = "error: not a directory"
		}
	} else {
		checks["media_path"] = "ok"
	}

	if s.skipBinaryChecks {
		checks["binaries"] = "ok"
		checks["js_runtime"] = "ok"
	} else {
		deps := s.getDependencies(ctx)
		var missingBins []string
		if !deps.YTDLP.Found {
			missingBins = append(missingBins, "yt-dlp")
		}
		if !deps.FFProbe.Found {
			missingBins = append(missingBins, "ffprobe")
		}
		if !deps.FFmpeg.Found {
			missingBins = append(missingBins, "ffmpeg")
		}
		if len(missingBins) > 0 {
			ready = false
			checks["binaries"] = "error: missing " + strings.Join(missingBins, ", ")
		} else {
			checks["binaries"] = "ok"
		}

		switch {
		case deps.JSRuntime.Configured == "none":
			checks["js_runtime"] = "disabled"
		case deps.JSRuntime.Found && deps.JSRuntime.Supported:
			checks["js_runtime"] = "ok (" + strings.TrimSpace(deps.JSRuntime.Runtime+" "+deps.JSRuntime.Version) + ")"
		default:
			ready = false
			checks["js_runtime"] = "error: " + deps.JSRuntime.Error
		}
	}

	if _, err := s.jf.GetSystemInfo(ctx); err != nil {
		if r.Context().Err() == nil {
			s.recordMediaServerUp(false)
		}
		ready = false
		checks[s.cfg.ServerType()] = "error: " + s.redactor.Error(err)
	} else {
		s.recordMediaServerUp(true)
		checks[s.cfg.ServerType()] = "ok"
	}

	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{
		"ready":  ready,
		"checks": checks,
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	invStats, err := s.db.GetItemStats(ctx)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(err))
		return
	}
	jobCounts, err := s.db.GetJobCounts(ctx)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(err))
		return
	}

	jfCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	jfStatus := map[string]any{"reachable": false}
	if info, jfErr := s.jf.GetSystemInfo(jfCtx); jfErr != nil {
		if ctx.Err() == nil {
			s.recordMediaServerUp(false)
		}
		jfStatus["error"] = s.redactor.Error(jfErr)
	} else {
		s.recordMediaServerUp(true)
		jfStatus["reachable"] = true
		jfStatus["server_name"] = info.ServerName
		jfStatus["version"] = info.Version
	}

	jobsPayload := make(map[string]int, len(jobCounts)+1)
	for st, cnt := range jobCounts {
		jobsPayload[string(st)] = cnt
	}
	jobsPayload["active"] = activeJobCount(jobCounts)

	cfgSummary := s.cfg.Summary()
	workerStatus := s.jobs.Status()
	deps := s.getDependencies(ctx)

	writeJSON(w, http.StatusOK, map[string]any{
		"version":          s.cfg.Version,
		"started_at":       s.startedAt.UTC(),
		"uptime_seconds":   time.Since(s.startedAt).Seconds(),
		s.cfg.ServerType(): jfStatus,
		"config":           cfgSummary,
		"inventory":        invStats,
		"jobs":             jobsPayload,
		"worker":           workerStatus,
		"youtube":          youtubeStatusPayload(workerStatus, cfgSummary.CookiesPresent),
		"dependencies":     deps,
		"scanner":          s.scanner.Status(),
	})
}

func activeJobCount(counts map[database.JobState]int) int {
	return counts[database.JobStateQueued] +
		counts[database.JobStateProbing] +
		counts[database.JobStateDownloading] +
		counts[database.JobStateValidating] +
		counts[database.JobStateRefreshing]
}

func youtubeStatusPayload(workerStatus jobs.RuntimeStatus, cookiesPresent bool) map[string]any {
	status := "ok"
	if workerStatus.YouTubeBlocked {
		status = "blocked"
	} else if workerStatus.CooldownUntil != nil {
		status = "rate_limited"
	}
	out := map[string]any{
		"status":               status,
		"blocked":              workerStatus.YouTubeBlocked,
		"consecutive_failures": workerStatus.RateLimitStreak,
		"cookies_present":      cookiesPresent,
	}
	if workerStatus.YouTubeBlockReason != "" {
		out["reason"] = workerStatus.YouTubeBlockReason
	}
	if workerStatus.YouTubeBlockedAt != nil {
		out["blocked_since"] = workerStatus.YouTubeBlockedAt
	}
	if workerStatus.CooldownUntil != nil {
		out["cooldown_until"] = workerStatus.CooldownUntil
	}
	if workerStatus.YouTubeLastError != "" {
		out["last_error"] = workerStatus.YouTubeLastError
	}
	return out
}

func (s *Server) handleResumeYouTube(w http.ResponseWriter, r *http.Request) {
	st := s.jobs.ResumeYouTube(r.Context())
	cfgSummary := s.cfg.Summary()
	writeJSON(w, http.StatusOK, map[string]any{
		"resumed": true,
		"worker":  st,
		"youtube": youtubeStatusPayload(st, cfgSummary.CookiesPresent),
	})
}

type scanRequest struct {
	DryRun              bool     `json:"dry_run"`
	QueueMissing        *bool    `json:"queue_missing"`
	Mode                string   `json:"mode"`
	TrailerDownloadMode string   `json:"trailer_download_mode"`
	ItemIDs             []string `json:"item_ids"`
	Limit               int      `json:"limit"`
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	var req scanRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	trailerMode := strings.ToLower(strings.TrimSpace(req.TrailerDownloadMode))
	if trailerMode != "" && trailerMode != config.TrailerDownloadModeAll && trailerMode != config.TrailerDownloadModeBest {
		writeError(w, r, http.StatusBadRequest, "invalid_trailer_mode", "trailer_download_mode must be one of all, best")
		return
	}
	if req.Limit < 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_query", "limit must be a non-negative integer")
		return
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "" && req.QueueMissing != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_scan_mode", "mode and queue_missing cannot be used together")
		return
	}

	var queueMissing, onlyNew bool
	if req.QueueMissing != nil {
		queueMissing = *req.QueueMissing
	} else {
		if mode == "" {
			mode = s.cfg.AutoDownloadMode
		}
		switch mode {
		case "all":
			queueMissing = true
		case "new":
			queueMissing = true
			onlyNew = true
		case "inventory", "off", "":
			// Inventory without creating jobs.
		default:
			writeError(w, r, http.StatusBadRequest, "invalid_scan_mode", "mode must be one of new, all, inventory")
			return
		}
	}

	summary, err := s.scanner.RunScan(r.Context(), scanner.ScanOptions{
		DryRun:              req.DryRun,
		QueueMissing:        queueMissing,
		OnlyNew:             onlyNew,
		TrailerDownloadMode: trailerMode,
		ItemIDs:             req.ItemIDs,
		Limit:               req.Limit,
		Source:              "api",
	})
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "scan_failed", s.redactor.Error(err))
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

type migrateRequest struct {
	DryRun  bool     `json:"dry_run"`
	Limit   int      `json:"limit"`
	ItemIDs []string `json:"item_ids"`
}

func (s *Server) handleMigrateTrailers(w http.ResponseWriter, r *http.Request) {
	var req migrateRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.Limit < 0 {
		writeError(w, r, http.StatusBadRequest, "invalid_query", "limit must be a non-negative integer")
		return
	}

	var cleanIDs []string
	if len(req.ItemIDs) > 0 {
		cleanIDs = make([]string, 0, len(req.ItemIDs))
		for _, rawID := range req.ItemIDs {
			trimmed := strings.TrimSpace(rawID)
			if trimmed == "" {
				writeError(w, r, http.StatusBadRequest, "invalid_query", "item_ids must not contain empty values")
				return
			}
			cleanIDs = append(cleanIDs, trimmed)
		}
	}

	summary, err := s.scanner.MigrateTrailers(r.Context(), scanner.MigrateOptions{
		DryRun:  req.DryRun,
		Limit:   req.Limit,
		ItemIDs: cleanIDs,
		Source:  "api",
	})
	if err != nil {
		if errors.Is(err, jellyfin.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "item_not_found", s.redactor.Error(err))
			return
		}
		writeError(w, r, http.StatusBadGateway, "migrate_failed", s.redactor.Error(err))
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleListItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var filter database.ItemFilter

	if rawMissing := strings.TrimSpace(q.Get("missing")); rawMissing != "" {
		b, err := strconv.ParseBool(rawMissing)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "missing must be true or false")
			return
		}
		filter.Missing = &b
	}
	filter.Type = strings.TrimSpace(q.Get("type"))
	filter.Query = strings.TrimSpace(q.Get("q"))
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "limit must be a positive integer")
			return
		}
		filter.Limit = n
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "offset must be a non-negative integer")
			return
		}
		filter.Offset = n
	}

	items, err := s.db.ListItems(r.Context(), filter)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(err))
		return
	}
	if items == nil {
		items = []database.ItemRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"count": len(items),
	})
}

func (s *Server) handleGetItem(w http.ResponseWriter, r *http.Request) {
	itemID := r.PathValue("itemId")
	item, err := s.db.GetItem(r.Context(), itemID)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "item_not_found", "item not found in inventory; trigger /api/v1/scan first")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(err))
		return
	}

	downloadedList, dlErr := s.db.ListDownloadedTrailers(r.Context(), itemID)
	if dlErr != nil {
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(dlErr))
		return
	}
	if downloadedList == nil {
		downloadedList = []database.DownloadedTrailerRecord{}
	}
	var downloaded *database.DownloadedTrailerRecord
	if len(downloadedList) > 0 {
		bestIdx := 0
		for i := 1; i < len(downloadedList); i++ {
			cur := downloadedList[i]
			best := downloadedList[bestIdx]
			if cur.DownloadedAt.After(best.DownloadedAt) ||
				(cur.DownloadedAt.Equal(best.DownloadedAt) && cur.FinalMediaPath < best.FinalMediaPath) {
				bestIdx = i
			}
		}
		latest := downloadedList[bestIdx]
		downloaded = &latest
	}

	activeJobs, jobErr := s.db.GetActiveJobsForItem(r.Context(), itemID)
	if jobErr != nil {
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(jobErr))
		return
	}
	if activeJobs == nil {
		activeJobs = []database.JobRecord{}
	}
	var activeJob *database.JobRecord
	if len(activeJobs) > 0 {
		first := activeJobs[0]
		activeJob = &first
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"item":                item,
		"downloaded_trailer":  downloaded,
		"downloaded_trailers": downloadedList,
		"active_job":          activeJob,
		"active_jobs":         activeJobs,
	})
}

func (s *Server) handleListCandidates(w http.ResponseWriter, r *http.Request) {
	itemID := r.PathValue("itemId")
	q := r.URL.Query()

	var langs []string
	if rawLangs := strings.TrimSpace(q.Get("languages")); rawLangs != "" {
		parsed, err := language.ParseList(rawLangs)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_query", err.Error())
			return
		}
		langs = parsed
	}
	var strictPtr *bool
	if rawStrict := strings.TrimSpace(q.Get("strict_language")); rawStrict != "" {
		b, err := strconv.ParseBool(rawStrict)
		if err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "strict_language must be true or false")
			return
		}
		strictPtr = &b
	}
	trailerMode := strings.ToLower(strings.TrimSpace(q.Get("trailer_download_mode")))
	if trailerMode == "" {
		trailerMode = s.cfg.EffectiveTrailerDownloadMode()
	} else if trailerMode != config.TrailerDownloadModeAll && trailerMode != config.TrailerDownloadModeBest {
		writeError(w, r, http.StatusBadRequest, "invalid_query", "trailer_download_mode must be all or best")
		return
	}

	jfItem, err := s.loadJellyfinItem(r.Context(), itemID)
	if err != nil {
		if errors.Is(err, jellyfin.ErrNotFound) || errors.Is(err, database.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "item_not_found", "item not found")
			return
		}
		writeError(w, r, http.StatusBadGateway, s.cfg.ServerType()+"_error", s.redactor.Error(err))
		return
	}

	res, err := s.discoverer.DiscoverWithOptions(r.Context(), *jfItem, candidates.DiscoverOptions{
		Languages:           langs,
		StrictLanguage:      strictPtr,
		TrailerDownloadMode: trailerMode,
	})
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "candidate_discovery_failed", s.redactor.Error(err))
		return
	}
	ranked := res.Candidates
	if ranked == nil {
		ranked = []candidates.Candidate{}
	}
	resolvedLangs := res.ResolvedLanguages
	if resolvedLangs == nil {
		resolvedLangs = []string{}
	}

	payload := map[string]any{
		"item_id":               jfItem.Id,
		"item_name":             jfItem.DisplayName(),
		"trailer_download_mode": trailerMode,
		"resolved_languages":    resolvedLangs,
		"strict_language":       res.StrictLanguage,
		"candidates":            ranked,
		"count":                 len(ranked),
	}
	if strings.TrimSpace(jfItem.SeriesName) != "" {
		payload["series_name"] = jfItem.SeriesName
	}
	if jfItem.IndexNumber != nil {
		payload["season_number"] = *jfItem.IndexNumber
	}
	if res.OriginalLanguage != "" {
		payload["original_language"] = res.OriginalLanguage
	}
	if res.YouTubeError != nil {
		payload["youtube_error"] = s.redactor.Error(res.YouTubeError)
	}
	writeJSON(w, http.StatusOK, payload)
}

type downloadRequest struct {
	CandidateURL        string   `json:"candidate_url"`
	VideoID             string   `json:"video_id"`
	Force               bool     `json:"force"`
	MaxHeight           int      `json:"max_height"`
	Languages           []string `json:"languages,omitempty"`
	StrictLanguage      *bool    `json:"strict_language,omitempty"`
	TrailerDownloadMode string   `json:"trailer_download_mode,omitempty"`
}

func (s *Server) handleDownloadItem(w http.ResponseWriter, r *http.Request) {
	itemID := r.PathValue("itemId")
	var req downloadRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	if req.MaxHeight != 0 && req.MaxHeight != 720 && req.MaxHeight != 1080 {
		writeError(w, r, http.StatusBadRequest, "invalid_max_height", "max_height must be 720 or 1080")
		return
	}
	if len(req.Languages) > 0 {
		if _, langErr := language.NormalizeConfigList(req.Languages); langErr != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_language", langErr.Error())
			return
		}
	}

	trailerMode := strings.ToLower(strings.TrimSpace(req.TrailerDownloadMode))
	if trailerMode == "" {
		trailerMode = s.cfg.EffectiveTrailerDownloadMode()
	} else if trailerMode != config.TrailerDownloadModeAll && trailerMode != config.TrailerDownloadModeBest {
		writeError(w, r, http.StatusBadRequest, "invalid_trailer_mode", "trailer_download_mode must be one of all, best")
		return
	}

	jfItem, err := s.loadJellyfinItem(r.Context(), itemID)
	if err != nil {
		if errors.Is(err, jellyfin.ErrNotFound) || errors.Is(err, database.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "item_not_found", "item not found")
			return
		}
		writeError(w, r, http.StatusBadGateway, s.cfg.ServerType()+"_error", s.redactor.Error(err))
		return
	}

	mediaDir, err := s.cfg.MediaPathMappings.ResolveMediaDir(s.cfg.MediaPath, jfItem.Type, jfItem.Path)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "invalid_media_path", err.Error())
		return
	}

	localTrailers, err := library.DetectLocalTrailers(mediaDir, s.cfg.TrailerDirName)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "invalid_media_path", err.Error())
		return
	}
	localIdx, err := jobs.ReconcileDownloadedTrailers(r.Context(), s.db, jfItem.Id, localTrailers)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(err))
		return
	}

	dateCreated := jellyfin.NormalizeTimestamp(jfItem.DateCreated)
	upsertItem := func() {
		dbRec := database.ItemRecord{
			JellyfinID:      jfItem.Id,
			Name:            jfItem.Name,
			OriginalTitle:   jfItem.OriginalTitle,
			Type:            jfItem.Type,
			ProductionYear:  jfItem.ProductionYear,
			DateCreated:     dateCreated,
			Path:            jfItem.Path,
			MediaDir:        mediaDir,
			SeriesID:        jfItem.SeriesId,
			SeriesName:      jfItem.SeriesName,
			SeasonNumber:    jfItem.IndexNumber,
			ProviderIds:     jfItem.ProviderIds,
			HasLocalTrailer: len(localTrailers) > 0,
			LocalTrailers:   localTrailers,
			LastScannedAt:   time.Now().UTC(),
		}
		for _, rt := range jfItem.RemoteTrailers {
			dbRec.RemoteTrailers = append(dbRec.RemoteTrailers, database.RemoteTrailerRecord{Name: rt.Name, Url: rt.Url})
		}
		_ = s.db.UpsertItem(r.Context(), dbRec)
	}

	trimmedURL := strings.TrimSpace(req.CandidateURL)
	trimmedVideoID := strings.TrimSpace(req.VideoID)
	explicitInput := cmp.Or(trimmedURL, trimmedVideoID)
	if explicitInput != "" {
		id, idErr := candidates.IdentifyTrailer(explicitInput)
		if idErr != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_candidate_url", idErr.Error())
			return
		}
		if trimmedURL != "" && trimmedVideoID != "" {
			vidID, vidErr := candidates.IdentifyTrailer(trimmedVideoID)
			if vidErr != nil {
				writeError(w, r, http.StatusBadRequest, "invalid_candidate_url", vidErr.Error())
				return
			}
			if vidID.CanonicalKey != id.CanonicalKey {
				writeError(w, r, http.StatusBadRequest, "invalid_candidate_url", "candidate_url and video_id refer to different trailers")
				return
			}
		}
		if !req.Force {
			if trailerMode == config.TrailerDownloadModeBest && len(localTrailers) > 0 {
				writeError(w, r, http.StatusConflict, "local_trailer_exists", "a local trailer already exists; pass force=true to replace it")
				return
			}
			if trailerMode == config.TrailerDownloadModeAll {
				if _, exists := localIdx.Find(id); exists {
					writeError(w, r, http.StatusConflict, "local_trailer_exists", "this trailer already exists locally; pass force=true to replace it")
					return
				}
			}
		}

		var trailerName string
		for _, rt := range jfItem.RemoteTrailers {
			rtID, rtErr := candidates.IdentifyTrailer(rt.Url)
			if rtErr == nil && rtID.CanonicalKey == id.CanonicalKey {
				if name := strings.TrimSpace(rt.Name); name != "" {
					trailerName = name
					break
				}
			}
		}

		upsertItem()
		job, enqErr := s.jobs.Enqueue(r.Context(), jobs.EnqueueRequest{
			ItemID:          jfItem.Id,
			ItemName:        jfItem.DisplayName(),
			ItemType:        jfItem.Type,
			ItemDateCreated: dateCreated,
			Priority:        jobs.PriorityHigh,
			CandidateURL:    id.NormalizedURL,
			VideoID:         id.YouTubeID,
			TrailerKey:      id.CanonicalKey,
			TrailerName:     trailerName,
			DownloadMode:    trailerMode,
			Force:           req.Force,
			MaxHeight:       req.MaxHeight,
			Languages:       req.Languages,
			StrictLanguage:  req.StrictLanguage,
			Source:          "manual",
		})
		if enqErr != nil {
			s.writeEnqueueError(w, r, enqErr)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"job":                   job,
			"jobs":                  []database.JobRecord{job},
			"count":                 1,
			"trailer_download_mode": trailerMode,
		})
		return
	}

	if trailerMode == config.TrailerDownloadModeBest {
		if len(localTrailers) > 0 && !req.Force {
			writeError(w, r, http.StatusConflict, "local_trailer_exists", "a local trailer already exists; pass force=true to replace it")
			return
		}
		upsertItem()
		job, enqErr := s.jobs.Enqueue(r.Context(), jobs.EnqueueRequest{
			ItemID:          jfItem.Id,
			ItemName:        jfItem.DisplayName(),
			ItemType:        jfItem.Type,
			ItemDateCreated: dateCreated,
			Priority:        jobs.PriorityHigh,
			DownloadMode:    config.TrailerDownloadModeBest,
			Force:           req.Force,
			MaxHeight:       req.MaxHeight,
			Languages:       req.Languages,
			StrictLanguage:  req.StrictLanguage,
			Source:          "manual",
		})
		if enqErr != nil {
			s.writeEnqueueError(w, r, enqErr)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"job":                   job,
			"jobs":                  []database.JobRecord{job},
			"count":                 1,
			"trailer_download_mode": config.TrailerDownloadModeBest,
		})
		return
	}

	// Automatic all-mode download: queue every distinct missing Jellyfin remote trailer,
	// or fall back to single TMDb discovery job when RemoteTrailers has no valid entries.
	remoteCands := candidates.DeduplicateRemoteTrailers(jfItem.RemoteTrailers)
	if len(remoteCands) == 0 {
		if len(localTrailers) > 0 && !req.Force {
			writeError(w, r, http.StatusConflict, "local_trailer_exists", "a local trailer already exists; pass force=true to replace it")
			return
		}
		upsertItem()
		job, enqErr := s.jobs.Enqueue(r.Context(), jobs.EnqueueRequest{
			ItemID:          jfItem.Id,
			ItemName:        jfItem.DisplayName(),
			ItemType:        jfItem.Type,
			ItemDateCreated: dateCreated,
			Priority:        jobs.PriorityHigh,
			DownloadMode:    config.TrailerDownloadModeAll,
			Force:           req.Force,
			MaxHeight:       req.MaxHeight,
			Languages:       req.Languages,
			StrictLanguage:  req.StrictLanguage,
			Source:          "manual",
		})
		if enqErr != nil {
			s.writeEnqueueError(w, r, enqErr)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"job":                   job,
			"jobs":                  []database.JobRecord{job},
			"count":                 1,
			"trailer_download_mode": config.TrailerDownloadModeAll,
		})
		return
	}

	upsertItem()
	var queued []database.JobRecord
	skippedExisting := 0
	skippedActive := 0
	for _, rc := range remoteCands {
		if !req.Force {
			if _, exists := localIdx.Find(rc.Identity); exists {
				skippedExisting++
				continue
			}
		}
		job, enqErr := s.jobs.Enqueue(r.Context(), jobs.EnqueueRequest{
			ItemID:          jfItem.Id,
			ItemName:        jfItem.DisplayName(),
			ItemType:        jfItem.Type,
			ItemDateCreated: dateCreated,
			Priority:        jobs.PriorityHigh,
			CandidateURL:    rc.Identity.NormalizedURL,
			VideoID:         rc.Identity.YouTubeID,
			TrailerKey:      rc.Identity.CanonicalKey,
			TrailerName:     rc.Name,
			DownloadMode:    config.TrailerDownloadModeAll,
			Force:           req.Force,
			MaxHeight:       req.MaxHeight,
			Languages:       req.Languages,
			StrictLanguage:  req.StrictLanguage,
			Source:          "manual",
		})
		if enqErr != nil {
			if errors.Is(enqErr, database.ErrActiveJobExists) {
				skippedActive++
				continue
			}
			s.writeEnqueueError(w, r, enqErr)
			return
		}
		queued = append(queued, job)
	}

	if len(queued) == 0 {
		if skippedActive > 0 {
			writeError(w, r, http.StatusConflict, "active_job_exists", "active download job(s) already exist for this item")
			return
		}
		writeError(w, r, http.StatusConflict, "local_trailer_exists", "all remote trailers already exist locally; pass force=true to replace them")
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"job":                    queued[0],
		"jobs":                   queued,
		"count":                  len(queued),
		"skipped_existing_count": skippedExisting,
		"skipped_active_count":   skippedActive,
		"trailer_download_mode":  config.TrailerDownloadModeAll,
	})
}

func (s *Server) writeEnqueueError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, database.ErrActiveJobExists) {
		writeError(w, r, http.StatusConflict, "active_job_exists", "an active download job already exists for this item")
		return
	}
	if errors.Is(err, candidates.ErrInvalidCandidateURL) {
		writeError(w, r, http.StatusBadRequest, "invalid_candidate_url", err.Error())
		return
	}
	if errors.Is(err, language.ErrInvalidLanguage) {
		writeError(w, r, http.StatusBadRequest, "invalid_language", err.Error())
		return
	}
	writeError(w, r, http.StatusInternalServerError, "enqueue_failed", s.redactor.Error(err))
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var filter database.JobFilter
	filter.State = strings.TrimSpace(q.Get("state"))
	filter.ItemID = strings.TrimSpace(q.Get("item_id"))
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "limit must be a positive integer")
			return
		}
		filter.Limit = n
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 {
			writeError(w, r, http.StatusBadRequest, "invalid_query", "offset must be a non-negative integer")
			return
		}
		filter.Offset = n
	}

	jobList, err := s.db.ListJobs(r.Context(), filter)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(err))
		return
	}
	if jobList == nil {
		jobList = []database.JobRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":  jobList,
		"count": len(jobList),
	})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("jobId")
	job, err := s.db.GetJob(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "db_error", s.redactor.Error(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("jobId")
	job, err := s.jobs.Cancel(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		writeError(w, r, http.StatusInternalServerError, "cancel_failed", s.redactor.Error(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job})
}

type jellyfinWebhookPayload struct {
	NotificationType string `json:"NotificationType"`
	ItemId           string `json:"ItemId"`
	Item             *struct {
		Id string `json:"Id"`
	} `json:"Item"`
}

func (s *Server) handleJellyfinWebhook(w http.ResponseWriter, r *http.Request) {
	var payload jellyfinWebhookPayload
	if err := decodeOptionalJSON(r, &payload); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if event := strings.TrimSpace(payload.NotificationType); event != "" && !strings.EqualFold(event, "ItemAdded") {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": false,
			"ignored":  true,
			"reason":   "notification is not ItemAdded",
		})
		return
	}

	itemID := strings.TrimSpace(payload.ItemId)
	if itemID == "" && payload.Item != nil {
		itemID = strings.TrimSpace(payload.Item.Id)
	}
	if itemID == "" {
		writeError(w, r, http.StatusBadRequest, "missing_item_id", "ItemId or Item.Id is required")
		return
	}

	s.bgWG.Add(1)
	go func(id string) {
		defer s.bgWG.Done()
		ctx, cancel := context.WithTimeout(s.bgCtx, 2*time.Minute)
		defer cancel()
		queueIfMissing := s.cfg.AutoDownloadMode == "new" || s.cfg.AutoDownloadMode == "all"
		_, _ = s.scanner.ScanSingleItem(ctx, id, queueIfMissing, "webhook")
	}(itemID)

	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true,
		"item_id":  itemID,
	})
}

type plexWebhookPayload struct {
	Event    string `json:"event"`
	Metadata struct {
		Type                 string `json:"type"`
		RatingKey            string `json:"ratingKey"`
		ParentRatingKey      string `json:"parentRatingKey"`
		GrandparentRatingKey string `json:"grandparentRatingKey"`
	} `json:"Metadata"`
}

func (s *Server) handlePlexWebhook(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)

	var payload plexWebhookPayload
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		if err := r.ParseMultipartForm(2 << 20); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_multipart", err.Error())
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		rawPayload := strings.TrimSpace(r.FormValue("payload"))
		if rawPayload == "" {
			writeError(w, r, http.StatusBadRequest, "missing_payload", "multipart payload field is required")
			return
		}
		if err := json.Unmarshal([]byte(rawPayload), &payload); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
	} else {
		if err := decodeOptionalJSON(r, &payload); err != nil {
			writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
	}

	if event := strings.TrimSpace(payload.Event); event != "" && !strings.EqualFold(event, "library.new") {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": false,
			"ignored":  true,
			"reason":   "event is not library.new",
		})
		return
	}

	var primary, secondary string
	switch strings.ToLower(strings.TrimSpace(payload.Metadata.Type)) {
	case "", "movie", "show":
		primary = strings.TrimSpace(payload.Metadata.RatingKey)
	case "season":
		primary = strings.TrimSpace(payload.Metadata.ParentRatingKey)
		if s.cfg.SeasonTrailers {
			secondary = strings.TrimSpace(payload.Metadata.RatingKey)
		}
	case "episode":
		primary = strings.TrimSpace(payload.Metadata.GrandparentRatingKey)
		if s.cfg.SeasonTrailers {
			secondary = strings.TrimSpace(payload.Metadata.ParentRatingKey)
		}
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": false,
			"ignored":  true,
			"reason":   "unsupported media type",
		})
		return
	}

	var itemIDs []string
	if primary != "" {
		itemIDs = append(itemIDs, primary)
	}
	if secondary != "" && secondary != primary {
		itemIDs = append(itemIDs, secondary)
	}
	if len(itemIDs) == 0 {
		writeError(w, r, http.StatusBadRequest, "missing_item_id", "Metadata.ratingKey is required")
		return
	}

	s.bgWG.Add(1)
	go func(ids []string) {
		defer s.bgWG.Done()
		ctx, cancel := context.WithTimeout(s.bgCtx, 2*time.Minute)
		defer cancel()
		queueIfMissing := s.cfg.AutoDownloadMode == "new" || s.cfg.AutoDownloadMode == "all"
		_, _ = s.scanner.RunScan(ctx, scanner.ScanOptions{
			ItemIDs:      ids,
			QueueMissing: queueIfMissing,
			Source:       "webhook",
		})
	}(itemIDs)

	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true,
		"item_id":  itemIDs[0],
		"item_ids": itemIDs,
	})
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(api.OpenAPISpec)
}

func (s *Server) handleFaviconSVG(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(docs.IconSVG)
}

func (s *Server) handleFaviconICO(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(docs.IconPNG)
}

func (s *Server) loadJellyfinItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error) {
	jfItem, err := s.loadRawJellyfinItem(ctx, itemID)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(jfItem.Type), "Season") && strings.TrimSpace(jfItem.SeriesId) != "" {
		if parent, pErr := s.loadRawJellyfinItem(ctx, jfItem.SeriesId); pErr == nil && parent != nil {
			jfItem.ApplyParentSeries(parent.Name, parent.OriginalTitle, parent.ProviderIds)
		}
	}
	return jfItem, nil
}

func (s *Server) loadRawJellyfinItem(ctx context.Context, itemID string) (*jellyfin.MediaItem, error) {
	if item, err := s.jf.GetItem(ctx, itemID); err == nil && item != nil {
		return item, nil
	} else if errors.Is(err, jellyfin.ErrNotFound) {
		return nil, err
	}

	// Fall back to cached inventory if Jellyfin is transiently unavailable.
	rec, dbErr := s.db.GetItem(ctx, itemID)
	if dbErr != nil {
		return nil, dbErr
	}
	jfItem := &jellyfin.MediaItem{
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
		jfItem.RemoteTrailers = append(jfItem.RemoteTrailers, jellyfin.RemoteTrailer{Name: rt.Name, Url: rt.Url})
	}
	return jfItem, nil
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	return json.Unmarshal(body, dst)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	writeJSON(w, status, apiErrorEnvelope{
		Error: apiErrorBody{
			Code:      code,
			Message:   msg,
			RequestID: requestIDFromContext(r.Context()),
		},
	})
}
