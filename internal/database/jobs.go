package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// JobState enumerates the lifecycle states of a download job.
type JobState string

const (
	JobStateQueued      JobState = "queued"
	JobStateProbing     JobState = "probing"
	JobStateDownloading JobState = "downloading"
	JobStateValidating  JobState = "validating"
	JobStateRefreshing  JobState = "refreshing"
	JobStateCompleted   JobState = "completed"
	JobStateFailed      JobState = "failed"
	JobStateCancelled   JobState = "cancelled"
)

// ErrActiveJobExists indicates an active (non-terminal) job already exists for the item.
var ErrActiveJobExists = errors.New("an active job already exists for this item")

// JobRecord represents a persisted download job row.
type JobRecord struct {
	ID              string     `json:"id"`
	JellyfinItemID  string     `json:"jellyfin_item_id"`
	ItemName        string     `json:"item_name"`
	ItemType        string     `json:"item_type"`
	CandidateURL    string     `json:"candidate_url,omitempty"`
	YouTubeVideoID  string     `json:"youtube_video_id,omitempty"`
	TrailerKey      string     `json:"trailer_key,omitempty"`
	TrailerName     string     `json:"trailer_name,omitempty"`
	DownloadMode    string     `json:"download_mode,omitempty"`
	State           JobState   `json:"state"`
	Priority        int        `json:"priority"`
	ItemDateCreated string     `json:"item_date_created,omitempty"`
	Force           bool       `json:"force"`
	MaxHeight       int        `json:"max_height"`
	Languages       []string   `json:"languages,omitempty"`
	StrictLanguage  bool       `json:"strict_language,omitempty"`
	AttemptCount    int        `json:"attempt_count"`
	MaxAttempts     int        `json:"max_attempts"`
	NextAttemptAt   time.Time  `json:"next_attempt_at"`
	LastError       string     `json:"last_error,omitempty"`
	LastErrorClass  string     `json:"last_error_class,omitempty"`
	FinalMediaPath  string     `json:"final_media_path,omitempty"`
	Source          string     `json:"source"`
	CreatedAt       time.Time  `json:"created_at"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// JobFilter filters jobs returned by ListJobs.
type JobFilter struct {
	State  string
	ItemID string
	Limit  int
	Offset int
}

// PermanentFailureRecord summarizes an active permanently failed (item, trailer_key) pair.
type PermanentFailureRecord struct {
	JellyfinItemID string
	TrailerKey     string
	LastError      string
	FailedAt       time.Time
}

// IsTerminal reports whether s is a finished job state.
func (s JobState) IsTerminal() bool {
	return s == JobStateCompleted || s == JobStateFailed || s == JobStateCancelled
}

// CreateJob inserts a new queued job, returning ErrActiveJobExists if the item already has a non-terminal job.
func (d *DB) CreateJob(ctx context.Context, job JobRecord) (JobRecord, error) {
	now := time.Now().UTC()
	if job.State == "" {
		job.State = JobStateQueued
	}
	if job.MaxHeight == 0 {
		job.MaxHeight = 1080
	}
	if job.MaxAttempts <= 0 {
		job.MaxAttempts = 3
	}
	if job.NextAttemptAt.IsZero() {
		job.NextAttemptAt = now
	}
	if job.Source == "" {
		job.Source = "manual"
	}
	if job.DownloadMode == "" {
		job.DownloadMode = "best"
	}
	job.CreatedAt = now
	job.UpdatedAt = now

	forceInt := 0
	if job.Force {
		forceInt = 1
	}
	strictInt := 0
	if job.StrictLanguage {
		strictInt = 1
	}
	langs := job.Languages
	if langs == nil {
		langs = []string{}
	}
	langsBytes, err := json.Marshal(langs)
	if err != nil {
		return JobRecord{}, err
	}

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return JobRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if !job.State.IsTerminal() {
		rows, qErr := tx.QueryContext(ctx, `
SELECT trailer_key, download_mode
FROM jobs
WHERE jellyfin_item_id = ?
  AND state IN ('queued','probing','downloading','validating','refreshing');`, job.JellyfinItemID)
		if qErr != nil {
			return JobRecord{}, qErr
		}
		conflict := false
		for rows.Next() {
			var existingKey, existingMode string
			if scanErr := rows.Scan(&existingKey, &existingMode); scanErr != nil {
				_ = rows.Close()
				return JobRecord{}, scanErr
			}
			if job.DownloadMode == "best" || existingMode == "best" ||
				job.TrailerKey == "" || existingKey == "" ||
				existingKey == job.TrailerKey {
				conflict = true
				break
			}
		}
		if closeErr := rows.Close(); closeErr != nil {
			return JobRecord{}, closeErr
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			return JobRecord{}, rowsErr
		}
		if conflict {
			return JobRecord{}, ErrActiveJobExists
		}
	}

	const q = `
INSERT INTO jobs (
	id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, trailer_key, trailer_name, download_mode,
	state, priority, item_date_created, force, max_height, languages_json, strict_language, attempt_count, max_attempts, next_attempt_at,
	last_error, last_error_class, final_media_path, source,
	created_at, started_at, completed_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?);`

	_, err = tx.ExecContext(ctx, q,
		job.ID, job.JellyfinItemID, job.ItemName, job.ItemType, job.CandidateURL, job.YouTubeVideoID, job.TrailerKey, job.TrailerName, job.DownloadMode,
		string(job.State), job.Priority, job.ItemDateCreated, forceInt, job.MaxHeight, string(langsBytes), strictInt, job.AttemptCount, job.MaxAttempts, formatTime(job.NextAttemptAt),
		job.LastError, job.LastErrorClass, job.FinalMediaPath, job.Source,
		formatTime(job.CreatedAt), formatTime(job.UpdatedAt),
	)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return JobRecord{}, ErrActiveJobExists
		}
		return JobRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return JobRecord{}, err
	}
	return job, nil
}

// GetActiveJobForItem returns the earliest non-terminal job for itemID if one exists.
func (d *DB) GetActiveJobForItem(ctx context.Context, itemID string) (*JobRecord, error) {
	const q = `
SELECT id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, trailer_key, trailer_name, download_mode,
       state, priority, item_date_created, force, max_height, languages_json, strict_language, attempt_count, max_attempts, next_attempt_at,
       last_error, last_error_class, final_media_path, source,
       created_at, started_at, completed_at, updated_at
FROM jobs
WHERE jellyfin_item_id = ?
  AND state IN ('queued','probing','downloading','validating','refreshing')
ORDER BY created_at ASC, id ASC
LIMIT 1;`
	rec, err := scanJobRow(d.sql.QueryRowContext(ctx, q, itemID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &rec, nil
}

// GetActiveJobsForItem returns all non-terminal jobs for itemID ordered oldest-first.
func (d *DB) GetActiveJobsForItem(ctx context.Context, itemID string) ([]JobRecord, error) {
	const q = `
SELECT id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, trailer_key, trailer_name, download_mode,
       state, priority, item_date_created, force, max_height, languages_json, strict_language, attempt_count, max_attempts, next_attempt_at,
       last_error, last_error_class, final_media_path, source,
       created_at, started_at, completed_at, updated_at
FROM jobs
WHERE jellyfin_item_id = ?
  AND state IN ('queued','probing','downloading','validating','refreshing')
ORDER BY created_at ASC, id ASC;`
	rows, err := d.sql.QueryContext(ctx, q, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []JobRecord
	for rows.Next() {
		rec, scanErr := scanJobRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// GetJob fetches a job by ID.
func (d *DB) GetJob(ctx context.Context, jobID string) (*JobRecord, error) {
	const q = `
SELECT id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, trailer_key, trailer_name, download_mode,
       state, priority, item_date_created, force, max_height, languages_json, strict_language, attempt_count, max_attempts, next_attempt_at,
       last_error, last_error_class, final_media_path, source,
       created_at, started_at, completed_at, updated_at
FROM jobs
WHERE id = ?;`
	rec, err := scanJobRow(d.sql.QueryRowContext(ctx, q, jobID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &rec, nil
}

// ListJobs queries jobs ordered newest first.
func (d *DB) ListJobs(ctx context.Context, f JobFilter) ([]JobRecord, error) {
	var conds []string
	var args []any

	if strings.TrimSpace(f.State) != "" {
		conds = append(conds, "LOWER(state) = LOWER(?)")
		args = append(args, strings.TrimSpace(f.State))
	}
	if strings.TrimSpace(f.ItemID) != "" {
		conds = append(conds, "jellyfin_item_id = ?")
		args = append(args, strings.TrimSpace(f.ItemID))
	}

	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	q := fmt.Sprintf(`
SELECT id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, trailer_key, trailer_name, download_mode,
       state, priority, item_date_created, force, max_height, languages_json, strict_language, attempt_count, max_attempts, next_attempt_at,
       last_error, last_error_class, final_media_path, source,
       created_at, started_at, completed_at, updated_at
FROM jobs
%s
ORDER BY created_at DESC, id DESC
LIMIT ? OFFSET ?;`, where)
	args = append(args, limit, offset)

	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []JobRecord
	for rows.Next() {
		rec, scanErr := scanJobRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ClaimNextReadyJob atomically transitions the oldest ready queued job to probing and increments attempt_count.
func (d *DB) ClaimNextReadyJob(ctx context.Context, now time.Time) (*JobRecord, error) {
	return d.claimNextReadyJob(ctx, now, false)
}

// ClaimNextReadyNonYouTubeJob atomically transitions the oldest ready non-YouTube queued job to probing.
// Discovery jobs with an empty candidate_url are skipped because they may probe YouTube candidates.
func (d *DB) ClaimNextReadyNonYouTubeJob(ctx context.Context, now time.Time) (*JobRecord, error) {
	return d.claimNextReadyJob(ctx, now, true)
}

func (d *DB) claimNextReadyJob(ctx context.Context, now time.Time, skipYouTube bool) (*JobRecord, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	extraWhere := ""
	if skipYouTube {
		extraWhere = `
  AND candidate_url != ''
  AND youtube_video_id = ''
  AND LOWER(trailer_key) NOT LIKE 'youtube:%'
  AND LOWER(candidate_url) NOT LIKE '%youtube.com%'
  AND LOWER(candidate_url) NOT LIKE '%youtu.be%'
  AND LOWER(candidate_url) NOT LIKE '%youtube-nocookie.com%'`
	}

	selectQ := fmt.Sprintf(`
SELECT id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, trailer_key, trailer_name, download_mode,
       state, priority, item_date_created, force, max_height, languages_json, strict_language, attempt_count, max_attempts, next_attempt_at,
       last_error, last_error_class, final_media_path, source,
       created_at, started_at, completed_at, updated_at
FROM jobs
WHERE state = 'queued' AND next_attempt_at <= ?%s
ORDER BY priority DESC, item_date_created DESC, next_attempt_at ASC, created_at ASC
LIMIT 1;`, extraWhere)

	rec, err := scanJobRow(tx.QueryRowContext(ctx, selectQ, formatTime(now)))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	nowStr := formatTime(now)
	rec.State = JobStateProbing
	rec.AttemptCount++
	if rec.StartedAt == nil {
		started := now.UTC()
		rec.StartedAt = &started
	}
	rec.UpdatedAt = now.UTC()

	const updateQ = `
UPDATE jobs
SET state = 'probing',
    attempt_count = ?,
    started_at = COALESCE(started_at, ?),
    updated_at = ?
WHERE id = ? AND state = 'queued';`
	res, err := tx.ExecContext(ctx, updateQ, rec.AttemptCount, nowStr, nowStr, rec.ID)
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return nil, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &rec, nil
}

// UpdateJobState updates a job's lifecycle state and optional candidate/path metadata.
func (d *DB) UpdateJobState(ctx context.Context, jobID string, state JobState, candidateURL, videoID, finalPath string) error {
	nowStr := formatTime(time.Now().UTC())
	var completedVal any
	if state.IsTerminal() {
		completedVal = nowStr
	}

	const q = `
UPDATE jobs
SET state = ?,
    candidate_url = COALESCE(NULLIF(?, ''), candidate_url),
    youtube_video_id = COALESCE(NULLIF(?, ''), youtube_video_id),
    final_media_path = COALESCE(NULLIF(?, ''), final_media_path),
    completed_at = COALESCE(?, completed_at),
    updated_at = ?
WHERE id = ?;`
	res, err := d.sql.ExecContext(ctx, q, string(state), candidateURL, videoID, finalPath, completedVal, nowStr, jobID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RequeueJobWithBackoff puts a failed attempt back into queued with next_attempt_at and error details.
func (d *DB) RequeueJobWithBackoff(ctx context.Context, jobID string, nextAttemptAt time.Time, maxAttempts int, errMsg, errClass string) error {
	nowStr := formatTime(time.Now().UTC())
	const q = `
UPDATE jobs
SET state = 'queued',
    next_attempt_at = ?,
    max_attempts = CASE WHEN ? > max_attempts THEN ? ELSE max_attempts END,
    last_error = ?,
    last_error_class = ?,
    updated_at = ?
WHERE id = ? AND state != 'cancelled';`
	_, err := d.sql.ExecContext(ctx, q, formatTime(nextAttemptAt), maxAttempts, maxAttempts, errMsg, errClass, nowStr, jobID)
	return err
}

// RequeueJobDeferred puts a deferred job back into queued without consuming an attempt.
func (d *DB) RequeueJobDeferred(ctx context.Context, jobID string, nextAttemptAt time.Time, errMsg, errClass string) error {
	nowStr := formatTime(time.Now().UTC())
	const q = `
UPDATE jobs
SET state = 'queued',
    attempt_count = CASE WHEN attempt_count > 0 THEN attempt_count - 1 ELSE 0 END,
    next_attempt_at = ?,
    last_error = ?,
    last_error_class = ?,
    updated_at = ?
WHERE id = ? AND state != 'cancelled';`
	_, err := d.sql.ExecContext(ctx, q, formatTime(nextAttemptAt), errMsg, errClass, nowStr, jobID)
	return err
}

// ReleaseDeferredYouTubeJobs makes queued jobs deferred by YouTube bot-blocks or rate limits immediately eligible.
func (d *DB) ReleaseDeferredYouTubeJobs(ctx context.Context, now time.Time) error {
	nowStr := formatTime(now.UTC())
	const q = `
UPDATE jobs
SET next_attempt_at = ?,
    updated_at = ?
WHERE state = 'queued'
  AND last_error_class IN ('bot_blocked', 'rate_limited')
  AND next_attempt_at > ?;`
	_, err := d.sql.ExecContext(ctx, q, nowStr, nowStr, nowStr)
	return err
}

// FailJob marks a job permanently failed with error details.
func (d *DB) FailJob(ctx context.Context, jobID, errMsg, errClass string) error {
	nowStr := formatTime(time.Now().UTC())
	const q = `
UPDATE jobs
SET state = 'failed',
    last_error = ?,
    last_error_class = ?,
    completed_at = ?,
    updated_at = ?
WHERE id = ? AND state != 'cancelled';`
	_, err := d.sql.ExecContext(ctx, q, errMsg, errClass, nowStr, nowStr, jobID)
	return err
}

// CancelJob marks an active/queued job as cancelled. Returns ErrNotFound if missing.
func (d *DB) CancelJob(ctx context.Context, jobID string) (*JobRecord, error) {
	nowStr := formatTime(time.Now().UTC())
	const q = `
UPDATE jobs
SET state = 'cancelled',
    completed_at = COALESCE(completed_at, ?),
    updated_at = ?
WHERE id = ? AND state IN ('queued','probing','downloading','validating','refreshing');`
	_, err := d.sql.ExecContext(ctx, q, nowStr, nowStr, jobID)
	if err != nil {
		return nil, err
	}
	return d.GetJob(ctx, jobID)
}

// RecoverInterruptedJobs resets jobs interrupted mid-flight back to queued so workers resume them after restart.
func (d *DB) RecoverInterruptedJobs(ctx context.Context) ([]JobRecord, error) {
	const selectQ = `
SELECT id, jellyfin_item_id, item_name, item_type, candidate_url, youtube_video_id, trailer_key, trailer_name, download_mode,
       state, priority, item_date_created, force, max_height, languages_json, strict_language, attempt_count, max_attempts, next_attempt_at,
       last_error, last_error_class, final_media_path, source,
       created_at, started_at, completed_at, updated_at
FROM jobs
WHERE state IN ('probing','downloading','validating','refreshing');`

	rows, err := d.sql.QueryContext(ctx, selectQ)
	if err != nil {
		return nil, err
	}
	var interrupted []JobRecord
	for rows.Next() {
		rec, scanErr := scanJobRow(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, scanErr
		}
		interrupted = append(interrupted, rec)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(interrupted) == 0 {
		return nil, nil
	}

	nowStr := formatTime(time.Now().UTC())
	const resetQ = `
UPDATE jobs
SET state = 'queued',
    next_attempt_at = ?,
    last_error = CASE WHEN last_error = '' THEN 'recovered after service restart' ELSE last_error END,
    updated_at = ?
WHERE state IN ('probing','downloading','validating','refreshing');`
	if _, err := d.sql.ExecContext(ctx, resetQ, nowStr, nowStr); err != nil {
		return nil, err
	}
	for i := range interrupted {
		interrupted[i].State = JobStateQueued
	}
	return interrupted, nil
}

// GetJobCounts returns job totals grouped by state.
func (d *DB) GetJobCounts(ctx context.Context) (map[JobState]int, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT state, COUNT(*) FROM jobs GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	counts := map[JobState]int{
		JobStateQueued:      0,
		JobStateProbing:     0,
		JobStateDownloading: 0,
		JobStateValidating:  0,
		JobStateRefreshing:  0,
		JobStateCompleted:   0,
		JobStateFailed:      0,
		JobStateCancelled:   0,
	}
	for rows.Next() {
		var state string
		var cnt int
		if err := rows.Scan(&state, &cnt); err != nil {
			return nil, err
		}
		counts[JobState(state)] = cnt
	}
	return counts, rows.Err()
}

// ListActivePermanentFailures returns every (jellyfin_item_id, trailer_key) pair whose most
// recent terminal non-cancelled job ended in state='failed' with last_error_class='permanent'.
func (d *DB) ListActivePermanentFailures(ctx context.Context) ([]PermanentFailureRecord, error) {
	const q = `
WITH perm AS (
	SELECT DISTINCT jellyfin_item_id, trailer_key
	FROM jobs
	WHERE state = 'failed' AND last_error_class = 'permanent'
)
SELECT j.jellyfin_item_id, j.trailer_key, j.state, j.last_error, j.last_error_class,
       COALESCE(NULLIF(j.completed_at, ''), j.updated_at), j.rowid
FROM perm
JOIN jobs j
  ON j.jellyfin_item_id = perm.jellyfin_item_id
 AND j.trailer_key = perm.trailer_key
WHERE j.state IN ('completed', 'failed');`

	rows, err := d.sql.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type pairKey struct {
		itemID     string
		trailerKey string
	}
	type latestTerminal struct {
		isPermanent bool
		lastError   string
		ts          time.Time
		rowid       int64
	}

	latest := make(map[pairKey]latestTerminal)
	for rows.Next() {
		var itemID, trailerKey, state, lastError, lastErrorClass, tsRaw string
		var rowid int64
		if err := rows.Scan(&itemID, &trailerKey, &state, &lastError, &lastErrorClass, &tsRaw, &rowid); err != nil {
			return nil, err
		}
		ts, _ := parseTime(tsRaw)
		key := pairKey{itemID: itemID, trailerKey: trailerKey}
		cur, exists := latest[key]
		if !exists || ts.After(cur.ts) || (ts.Equal(cur.ts) && rowid > cur.rowid) {
			latest[key] = latestTerminal{
				isPermanent: state == string(JobStateFailed) && lastErrorClass == "permanent",
				lastError:   lastError,
				ts:          ts,
				rowid:       rowid,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []PermanentFailureRecord
	for key, cur := range latest {
		if cur.isPermanent {
			out = append(out, PermanentFailureRecord{
				JellyfinItemID: key.itemID,
				TrailerKey:     key.trailerKey,
				LastError:      cur.lastError,
				FailedAt:       cur.ts,
			})
		}
	}
	return out, nil
}

func scanJobRow(row scannable) (JobRecord, error) {
	var rec JobRecord
	var stateStr string
	var forceInt, strictInt int
	var langsJSON string
	var nextAttemptRaw, createdRaw, updatedRaw string
	var startedNull, completedNull sql.NullString

	err := row.Scan(
		&rec.ID, &rec.JellyfinItemID, &rec.ItemName, &rec.ItemType, &rec.CandidateURL, &rec.YouTubeVideoID, &rec.TrailerKey, &rec.TrailerName, &rec.DownloadMode,
		&stateStr, &rec.Priority, &rec.ItemDateCreated, &forceInt, &rec.MaxHeight, &langsJSON, &strictInt, &rec.AttemptCount, &rec.MaxAttempts, &nextAttemptRaw,
		&rec.LastError, &rec.LastErrorClass, &rec.FinalMediaPath, &rec.Source,
		&createdRaw, &startedNull, &completedNull, &updatedRaw,
	)
	if err != nil {
		return JobRecord{}, err
	}

	rec.State = JobState(stateStr)
	rec.Force = forceInt == 1
	rec.StrictLanguage = strictInt == 1
	if langsJSON != "" && langsJSON != "[]" {
		_ = json.Unmarshal([]byte(langsJSON), &rec.Languages)
	}
	rec.NextAttemptAt, _ = parseTime(nextAttemptRaw)
	rec.CreatedAt, _ = parseTime(createdRaw)
	rec.UpdatedAt, _ = parseTime(updatedRaw)
	if startedNull.Valid && startedNull.String != "" {
		if t, parseErr := parseTime(startedNull.String); parseErr == nil {
			rec.StartedAt = &t
		}
	}
	if completedNull.Valid && completedNull.String != "" {
		if t, parseErr := parseTime(completedNull.String); parseErr == nil {
			rec.CompletedAt = &t
		}
	}
	return rec, nil
}
