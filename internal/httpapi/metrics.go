package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sajadabedi/reeleel/internal/database"
)

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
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

	mediaServerUp := 0
	if s.isMediaServerUp(ctx) {
		mediaServerUp = 1
	}

	workerStatus := s.jobs.Status()
	scannerStatus := s.scanner.Status()
	ytState := "ok"
	if workerStatus.YouTubeBlocked {
		ytState = "blocked"
	} else if workerStatus.CooldownUntil != nil {
		ytState = "rate_limited"
	}

	var b strings.Builder
	b.Grow(2048)

	fmt.Fprintf(&b, "# HELP reeleel_build_info Static build and runtime configuration information.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_build_info gauge\n")
	fmt.Fprintf(&b, "reeleel_build_info{version=\"%s\",server_type=\"%s\",auto_download_mode=\"%s\",trailer_download_mode=\"%s\"} 1\n",
		escapePromLabel(s.cfg.Version),
		escapePromLabel(s.cfg.ServerType()),
		escapePromLabel(s.cfg.AutoDownloadMode),
		escapePromLabel(s.cfg.EffectiveTrailerDownloadMode()),
	)

	fmt.Fprintf(&b, "# HELP reeleel_uptime_seconds Process uptime in seconds.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_uptime_seconds gauge\n")
	fmt.Fprintf(&b, "reeleel_uptime_seconds %.3f\n", time.Since(s.startedAt).Seconds())

	fmt.Fprintf(&b, "# HELP reeleel_media_server_up Whether the configured media server is reachable (1 = up, 0 = down).\n")
	fmt.Fprintf(&b, "# TYPE reeleel_media_server_up gauge\n")
	fmt.Fprintf(&b, "reeleel_media_server_up{server_type=\"%s\"} %d\n", escapePromLabel(s.cfg.ServerType()), mediaServerUp)

	fmt.Fprintf(&b, "# HELP reeleel_inventory_items_total Total inventoried media items.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_inventory_items_total gauge\n")
	fmt.Fprintf(&b, "reeleel_inventory_items_total %d\n", invStats.Total)

	fmt.Fprintf(&b, "# HELP reeleel_inventory_items Inventoried media items by type.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_inventory_items gauge\n")
	fmt.Fprintf(&b, "reeleel_inventory_items{type=\"movie\"} %d\n", invStats.Movies)
	fmt.Fprintf(&b, "reeleel_inventory_items{type=\"series\"} %d\n", invStats.Series)
	fmt.Fprintf(&b, "reeleel_inventory_items{type=\"season\"} %d\n", invStats.Seasons)

	fmt.Fprintf(&b, "# HELP reeleel_inventory_items_with_trailer Inventoried media items that have at least one local trailer.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_inventory_items_with_trailer gauge\n")
	fmt.Fprintf(&b, "reeleel_inventory_items_with_trailer %d\n", invStats.WithTrailer)

	fmt.Fprintf(&b, "# HELP reeleel_inventory_items_missing_trailer Inventoried media items missing a local trailer.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_inventory_items_missing_trailer gauge\n")
	fmt.Fprintf(&b, "reeleel_inventory_items_missing_trailer %d\n", invStats.Missing)

	fmt.Fprintf(&b, "# HELP reeleel_downloaded_trailers_total Total trailer files downloaded and tracked by Reeleel.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_downloaded_trailers_total gauge\n")
	fmt.Fprintf(&b, "reeleel_downloaded_trailers_total %d\n", invStats.DownloadedTrailers)

	fmt.Fprintf(&b, "# HELP reeleel_downloaded_trailers_bytes Total size in bytes of tracked downloaded trailer files.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_downloaded_trailers_bytes gauge\n")
	fmt.Fprintf(&b, "reeleel_downloaded_trailers_bytes %d\n", invStats.DownloadedBytes)

	fmt.Fprintf(&b, "# HELP reeleel_jobs Download job counts by state.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_jobs gauge\n")
	jobStates := []database.JobState{
		database.JobStateQueued,
		database.JobStateProbing,
		database.JobStateDownloading,
		database.JobStateValidating,
		database.JobStateRefreshing,
		database.JobStateCompleted,
		database.JobStateFailed,
		database.JobStateCancelled,
	}
	for _, st := range jobStates {
		fmt.Fprintf(&b, "reeleel_jobs{state=%q} %d\n", string(st), jobCounts[st])
	}

	fmt.Fprintf(&b, "# HELP reeleel_jobs_active Total active (non-terminal) download jobs.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_jobs_active gauge\n")
	fmt.Fprintf(&b, "reeleel_jobs_active %d\n", activeJobCount(jobCounts))

	fmt.Fprintf(&b, "# HELP reeleel_youtube_status Current YouTube downloader circuit-breaker state (1 = active state).\n")
	fmt.Fprintf(&b, "# TYPE reeleel_youtube_status gauge\n")
	for _, state := range []string{"ok", "rate_limited", "blocked"} {
		v := 0
		if ytState == state {
			v = 1
		}
		fmt.Fprintf(&b, "reeleel_youtube_status{state=%q} %d\n", state, v)
	}

	fmt.Fprintf(&b, "# HELP reeleel_youtube_consecutive_failures Consecutive YouTube rate-limit or bot-challenge failures.\n")
	fmt.Fprintf(&b, "# TYPE reeleel_youtube_consecutive_failures gauge\n")
	fmt.Fprintf(&b, "reeleel_youtube_consecutive_failures %d\n", workerStatus.RateLimitStreak)

	scanning := 0
	if scannerStatus.Scanning {
		scanning = 1
	}
	fmt.Fprintf(&b, "# HELP reeleel_scanner_scanning Whether a library scan is currently running (1 = running, 0 = idle).\n")
	fmt.Fprintf(&b, "# TYPE reeleel_scanner_scanning gauge\n")
	fmt.Fprintf(&b, "reeleel_scanner_scanning %d\n", scanning)

	var lastScanTS int64
	if scannerStatus.LastScanAt != nil {
		lastScanTS = scannerStatus.LastScanAt.UTC().Unix()
	}
	fmt.Fprintf(&b, "# HELP reeleel_scanner_last_scan_timestamp_seconds Unix timestamp of the last completed library scan (0 if never).\n")
	fmt.Fprintf(&b, "# TYPE reeleel_scanner_last_scan_timestamp_seconds gauge\n")
	fmt.Fprintf(&b, "reeleel_scanner_last_scan_timestamp_seconds %d\n", lastScanTS)

	lastScanErr := 0
	if scannerStatus.LastScanError != "" {
		lastScanErr = 1
	}
	fmt.Fprintf(&b, "# HELP reeleel_scanner_last_scan_error Whether the last library scan ended with an error (1 = error, 0 = ok).\n")
	fmt.Fprintf(&b, "# TYPE reeleel_scanner_last_scan_error gauge\n")
	fmt.Fprintf(&b, "reeleel_scanner_last_scan_error %d\n", lastScanErr)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, b.String())
}

var promLabelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapePromLabel(s string) string {
	return promLabelEscaper.Replace(s)
}
