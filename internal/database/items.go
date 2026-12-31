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

// ErrNotFound indicates a record does not exist in SQLite.
var ErrNotFound = errors.New("record not found")

// RemoteTrailerRecord mirrors Jellyfin's RemoteTrailers entry persisted in SQLite.
type RemoteTrailerRecord struct {
	Name string `json:"Name"`
	Url  string `json:"Url"`
}

// ItemRecord represents an inventoried Movie, Series, or Season item in SQLite.
type ItemRecord struct {
	JellyfinID      string                `json:"jellyfin_id"`
	Name            string                `json:"name"`
	OriginalTitle   string                `json:"original_title,omitempty"`
	Type            string                `json:"type"`
	ProductionYear  int                   `json:"production_year"`
	DateCreated     string                `json:"date_created,omitempty"`
	Path            string                `json:"path"`
	MediaDir        string                `json:"media_dir"`
	SeriesID        string                `json:"series_id,omitempty"`
	SeriesName      string                `json:"series_name,omitempty"`
	SeasonNumber    *int                  `json:"season_number,omitempty"`
	ProviderIds     map[string]string     `json:"provider_ids"`
	RemoteTrailers  []RemoteTrailerRecord `json:"remote_trailers"`
	HasLocalTrailer bool                  `json:"has_local_trailer"`
	LocalTrailers   []string              `json:"local_trailers"`
	LastScannedAt   time.Time             `json:"last_scanned_at"`
	UpdatedAt       time.Time             `json:"updated_at"`
}

// ItemFilter filters items returned by ListItems.
type ItemFilter struct {
	Missing *bool
	Type    string
	Query   string
	Limit   int
	Offset  int
}

// ItemStats summarizes inventory counts for /api/v1/status.
type ItemStats struct {
	Total              int   `json:"total"`
	Movies             int   `json:"movies"`
	Series             int   `json:"series"`
	Seasons            int   `json:"seasons"`
	WithTrailer        int   `json:"with_trailer"`
	Missing            int   `json:"missing"`
	DownloadedTrailers int   `json:"downloaded_trailers"`
	DownloadedBytes    int64 `json:"downloaded_bytes"`
}

// DownloadedTrailerRecord captures validated download provenance for an item.
type DownloadedTrailerRecord struct {
	JellyfinItemID  string    `json:"jellyfin_item_id"`
	TrailerKey      string    `json:"trailer_key,omitempty"`
	Provider        string    `json:"provider,omitempty"`
	VideoID         string    `json:"video_id,omitempty"`
	YouTubeVideoID  string    `json:"youtube_video_id,omitempty"`
	CandidateURL    string    `json:"candidate_url"`
	TrailerName     string    `json:"trailer_name,omitempty"`
	FinalMediaPath  string    `json:"final_media_path"`
	Language        string    `json:"language,omitempty"`
	Width           int       `json:"width"`
	Height          int       `json:"height"`
	DurationSeconds float64   `json:"duration_seconds"`
	VideoCodec      string    `json:"video_codec"`
	AudioCodec      string    `json:"audio_codec"`
	SizeBytes       int64     `json:"size_bytes"`
	DownloadedAt    time.Time `json:"downloaded_at"`
}

// UpsertItem inserts or updates an item record.
func (d *DB) UpsertItem(ctx context.Context, item ItemRecord) error {
	now := time.Now().UTC()
	if item.LastScannedAt.IsZero() {
		item.LastScannedAt = now
	}
	item.UpdatedAt = now

	if item.ProviderIds == nil {
		item.ProviderIds = map[string]string{}
	}
	if item.RemoteTrailers == nil {
		item.RemoteTrailers = []RemoteTrailerRecord{}
	}
	if item.LocalTrailers == nil {
		item.LocalTrailers = []string{}
	}

	provBytes, err := json.Marshal(item.ProviderIds)
	if err != nil {
		return err
	}
	remoteBytes, err := json.Marshal(item.RemoteTrailers)
	if err != nil {
		return err
	}
	localBytes, err := json.Marshal(item.LocalTrailers)
	if err != nil {
		return err
	}

	hasLocal := 0
	if item.HasLocalTrailer {
		hasLocal = 1
	}

	var seasonNum sql.NullInt64
	if item.SeasonNumber != nil {
		seasonNum = sql.NullInt64{Int64: int64(*item.SeasonNumber), Valid: true}
	}

	const q = `
INSERT INTO items (
	jellyfin_id, name, original_title, type, production_year, date_created, path, media_dir,
	series_id, series_name, season_number,
	provider_ids_json, remote_trailers_json, has_local_trailer, local_trailers_json,
	last_scanned_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(jellyfin_id) DO UPDATE SET
	name = excluded.name,
	original_title = excluded.original_title,
	type = excluded.type,
	production_year = excluded.production_year,
	date_created = excluded.date_created,
	path = excluded.path,
	media_dir = excluded.media_dir,
	series_id = excluded.series_id,
	series_name = excluded.series_name,
	season_number = excluded.season_number,
	provider_ids_json = excluded.provider_ids_json,
	remote_trailers_json = excluded.remote_trailers_json,
	has_local_trailer = excluded.has_local_trailer,
	local_trailers_json = excluded.local_trailers_json,
	last_scanned_at = excluded.last_scanned_at,
	updated_at = excluded.updated_at;`

	_, err = d.sql.ExecContext(ctx, q,
		item.JellyfinID, item.Name, item.OriginalTitle, item.Type, item.ProductionYear, item.DateCreated, item.Path, item.MediaDir,
		item.SeriesID, item.SeriesName, seasonNum,
		string(provBytes), string(remoteBytes), hasLocal, string(localBytes),
		formatTime(item.LastScannedAt), formatTime(item.UpdatedAt),
	)
	return err
}

// UpdateItemLocalTrailers refreshes local trailer presence for a single item.
func (d *DB) UpdateItemLocalTrailers(ctx context.Context, jellyfinID string, trailers []string) error {
	if trailers == nil {
		trailers = []string{}
	}
	localBytes, err := json.Marshal(trailers)
	if err != nil {
		return err
	}
	hasLocal := 0
	if len(trailers) > 0 {
		hasLocal = 1
	}
	_, err = d.sql.ExecContext(
		ctx,
		`UPDATE items SET has_local_trailer = ?, local_trailers_json = ?, updated_at = ? WHERE jellyfin_id = ?`,
		hasLocal, string(localBytes), formatTime(time.Now().UTC()), jellyfinID,
	)
	return err
}

// GetItem fetches a single item by Jellyfin ID.
func (d *DB) GetItem(ctx context.Context, jellyfinID string) (*ItemRecord, error) {
	const q = `
SELECT jellyfin_id, name, original_title, type, production_year, date_created, path, media_dir,
       series_id, series_name, season_number,
       provider_ids_json, remote_trailers_json, has_local_trailer, local_trailers_json,
       last_scanned_at, updated_at
FROM items
WHERE jellyfin_id = ?;`
	row := d.sql.QueryRowContext(ctx, q, jellyfinID)
	rec, err := scanItemRow(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &rec, nil
}

// ListItems queries inventoried items using optional filters.
func (d *DB) ListItems(ctx context.Context, f ItemFilter) ([]ItemRecord, error) {
	var conds []string
	var args []any

	if f.Missing != nil {
		if *f.Missing {
			conds = append(conds, "has_local_trailer = 0")
		} else {
			conds = append(conds, "has_local_trailer = 1")
		}
	}
	if strings.TrimSpace(f.Type) != "" {
		conds = append(conds, "LOWER(type) = LOWER(?)")
		args = append(args, strings.TrimSpace(f.Type))
	}
	if strings.TrimSpace(f.Query) != "" {
		conds = append(conds, "(LOWER(name) LIKE ? OR LOWER(series_name) LIKE ?)")
		needle := "%" + strings.ToLower(strings.TrimSpace(f.Query)) + "%"
		args = append(args, needle, needle)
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
SELECT jellyfin_id, name, original_title, type, production_year, date_created, path, media_dir,
       series_id, series_name, season_number,
       provider_ids_json, remote_trailers_json, has_local_trailer, local_trailers_json,
       last_scanned_at, updated_at
FROM items
%s
ORDER BY date_created DESC, name COLLATE NOCASE ASC, jellyfin_id ASC
LIMIT ? OFFSET ?;`, where)
	args = append(args, limit, offset)

	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ItemRecord
	for rows.Next() {
		rec, scanErr := scanItemRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// PruneItemsMissingFrom removes items from the inventory table that were not present in a full Jellyfin scan.
func (d *DB) PruneItemsMissingFrom(ctx context.Context, presentIDs map[string]struct{}) (int64, error) {
	rows, err := d.sql.QueryContext(ctx, "SELECT jellyfin_id FROM items")
	if err != nil {
		return 0, err
	}
	var toDelete []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if _, ok := presentIDs[id]; !ok {
			toDelete = append(toDelete, id)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(toDelete) == 0 {
		return 0, nil
	}

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	var deleted int64
	for _, id := range toDelete {
		res, delErr := tx.ExecContext(ctx, "DELETE FROM items WHERE jellyfin_id = ?", id)
		if delErr != nil {
			_ = tx.Rollback()
			return 0, delErr
		}
		if _, dlErr := tx.ExecContext(ctx, "DELETE FROM downloaded_trailers WHERE jellyfin_item_id = ?", id); dlErr != nil {
			_ = tx.Rollback()
			return 0, dlErr
		}
		n, _ := res.RowsAffected()
		deleted += n
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}

// GetItemStats returns aggregated counts for inventoried items.
func (d *DB) GetItemStats(ctx context.Context) (ItemStats, error) {
	var stats ItemStats
	const q = `
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN LOWER(type) = 'movie' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN LOWER(type) = 'series' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN LOWER(type) = 'season' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN has_local_trailer = 1 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN has_local_trailer = 0 THEN 1 ELSE 0 END), 0)
FROM items;`
	err := d.sql.QueryRowContext(ctx, q).Scan(
		&stats.Total,
		&stats.Movies,
		&stats.Series,
		&stats.Seasons,
		&stats.WithTrailer,
		&stats.Missing,
	)
	if err != nil {
		return stats, err
	}
	err = d.sql.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM downloaded_trailers;`).Scan(
		&stats.DownloadedTrailers,
		&stats.DownloadedBytes,
	)
	return stats, err
}

// UpsertDownloadedTrailer records source and ffprobe metadata for a downloaded trailer.
func (d *DB) UpsertDownloadedTrailer(ctx context.Context, rec DownloadedTrailerRecord) error {
	if rec.DownloadedAt.IsZero() {
		rec.DownloadedAt = time.Now().UTC()
	}
	if rec.TrailerKey == "" {
		switch {
		case rec.YouTubeVideoID != "":
			rec.TrailerKey = "youtube:" + rec.YouTubeVideoID
		case rec.Provider != "" && rec.VideoID != "":
			rec.TrailerKey = rec.Provider + ":" + rec.VideoID
		case rec.CandidateURL != "":
			rec.TrailerKey = "url:" + rec.CandidateURL
		default:
			rec.TrailerKey = "path:" + rec.FinalMediaPath
		}
	}
	if rec.Provider == "" && rec.YouTubeVideoID != "" {
		rec.Provider = "youtube"
	}
	if rec.VideoID == "" && rec.YouTubeVideoID != "" {
		rec.VideoID = rec.YouTubeVideoID
	}

	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if rec.FinalMediaPath != "" {
		if _, err := tx.ExecContext(
			ctx,
			`DELETE FROM downloaded_trailers WHERE jellyfin_item_id = ? AND final_media_path = ? AND trailer_key != ?;`,
			rec.JellyfinItemID, rec.FinalMediaPath, rec.TrailerKey,
		); err != nil {
			return err
		}
	}

	const q = `
INSERT INTO downloaded_trailers (
	jellyfin_item_id, trailer_key, provider, video_id, youtube_video_id, candidate_url, trailer_name,
	final_media_path, language, width, height, duration_seconds, video_codec, audio_codec, size_bytes, downloaded_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(jellyfin_item_id, trailer_key) DO UPDATE SET
	provider = excluded.provider,
	video_id = excluded.video_id,
	youtube_video_id = excluded.youtube_video_id,
	candidate_url = excluded.candidate_url,
	trailer_name = excluded.trailer_name,
	final_media_path = excluded.final_media_path,
	language = excluded.language,
	width = excluded.width,
	height = excluded.height,
	duration_seconds = excluded.duration_seconds,
	video_codec = excluded.video_codec,
	audio_codec = excluded.audio_codec,
	size_bytes = excluded.size_bytes,
	downloaded_at = excluded.downloaded_at;`
	if _, err := tx.ExecContext(ctx, q,
		rec.JellyfinItemID, rec.TrailerKey, rec.Provider, rec.VideoID, rec.YouTubeVideoID, rec.CandidateURL, rec.TrailerName,
		rec.FinalMediaPath, rec.Language, rec.Width, rec.Height, rec.DurationSeconds, rec.VideoCodec, rec.AudioCodec,
		rec.SizeBytes, formatTime(rec.DownloadedAt),
	); err != nil {
		return err
	}
	return tx.Commit()
}

// GetDownloadedTrailer fetches the most recent provenance record for an item if one exists.
func (d *DB) GetDownloadedTrailer(ctx context.Context, jellyfinID string) (*DownloadedTrailerRecord, error) {
	const q = `
SELECT jellyfin_item_id, trailer_key, provider, video_id, youtube_video_id, candidate_url, trailer_name,
       final_media_path, language, width, height, duration_seconds, video_codec, audio_codec, size_bytes, downloaded_at
FROM downloaded_trailers
WHERE jellyfin_item_id = ?
ORDER BY downloaded_at DESC, final_media_path ASC
LIMIT 1;`
	rec, err := scanDownloadedTrailerRow(d.sql.QueryRowContext(ctx, q, jellyfinID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &rec, nil
}

// ListDownloadedTrailers fetches all persisted trailer provenance records for an item ordered oldest-first.
func (d *DB) ListDownloadedTrailers(ctx context.Context, jellyfinID string) ([]DownloadedTrailerRecord, error) {
	const q = `
SELECT jellyfin_item_id, trailer_key, provider, video_id, youtube_video_id, candidate_url, trailer_name,
       final_media_path, language, width, height, duration_seconds, video_codec, audio_codec, size_bytes, downloaded_at
FROM downloaded_trailers
WHERE jellyfin_item_id = ?
ORDER BY downloaded_at ASC, final_media_path ASC;`
	rows, err := d.sql.QueryContext(ctx, q, jellyfinID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DownloadedTrailerRecord
	for rows.Next() {
		rec, scanErr := scanDownloadedTrailerRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DeleteDownloadedTrailer deletes a single downloaded trailer provenance row for an item.
func (d *DB) DeleteDownloadedTrailer(ctx context.Context, jellyfinID, trailerKey string) error {
	_, err := d.sql.ExecContext(
		ctx,
		`DELETE FROM downloaded_trailers WHERE jellyfin_item_id = ? AND trailer_key = ?`,
		jellyfinID, trailerKey,
	)
	return err
}

// DeleteDownloadedTrailersByPath deletes any downloaded trailer provenance rows for jellyfinID pointing to finalMediaPath.
func (d *DB) DeleteDownloadedTrailersByPath(ctx context.Context, jellyfinID, finalMediaPath string) error {
	_, err := d.sql.ExecContext(
		ctx,
		`DELETE FROM downloaded_trailers WHERE jellyfin_item_id = ? AND final_media_path = ?`,
		jellyfinID, finalMediaPath,
	)
	return err
}

// UpdateDownloadedTrailerPath updates final_media_path for any downloaded_trailers rows of jellyfinID
// matching oldPath (for example after migrating an inline trailer into a trailers subdirectory).
func (d *DB) UpdateDownloadedTrailerPath(ctx context.Context, jellyfinID, oldPath, newPath string) error {
	_, err := d.sql.ExecContext(
		ctx,
		`UPDATE downloaded_trailers SET final_media_path = ? WHERE jellyfin_item_id = ? AND final_media_path = ?`,
		newPath, jellyfinID, oldPath,
	)
	return err
}

func scanDownloadedTrailerRow(row scannable) (DownloadedTrailerRecord, error) {
	var rec DownloadedTrailerRecord
	var ts string
	err := row.Scan(
		&rec.JellyfinItemID, &rec.TrailerKey, &rec.Provider, &rec.VideoID, &rec.YouTubeVideoID, &rec.CandidateURL, &rec.TrailerName,
		&rec.FinalMediaPath, &rec.Language, &rec.Width, &rec.Height, &rec.DurationSeconds, &rec.VideoCodec, &rec.AudioCodec,
		&rec.SizeBytes, &ts,
	)
	if err != nil {
		return DownloadedTrailerRecord{}, err
	}
	rec.DownloadedAt, _ = parseTime(ts)
	return rec, nil
}

// SetScanMetadata persists a small scan status value in SQLite.
func (d *DB) SetScanMetadata(ctx context.Context, key, value string) error {
	_, err := d.sql.ExecContext(
		ctx,
		`INSERT INTO scan_metadata (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at;`,
		key, value, formatTime(time.Now().UTC()),
	)
	return err
}

// GetScanMetadata reads a persisted scan status value if present.
func (d *DB) GetScanMetadata(ctx context.Context, key string) (string, error) {
	var val string
	err := d.sql.QueryRowContext(ctx, `SELECT value FROM scan_metadata WHERE key = ?`, key).Scan(&val)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	return val, nil
}

type scannable interface {
	Scan(dest ...any) error
}

func scanItemRow(row scannable) (ItemRecord, error) {
	var rec ItemRecord
	var provJSON, remoteJSON, localJSON string
	var hasLocal int
	var seasonNum sql.NullInt64
	var lastScannedRaw, updatedRaw string

	err := row.Scan(
		&rec.JellyfinID, &rec.Name, &rec.OriginalTitle, &rec.Type, &rec.ProductionYear, &rec.DateCreated, &rec.Path, &rec.MediaDir,
		&rec.SeriesID, &rec.SeriesName, &seasonNum,
		&provJSON, &remoteJSON, &hasLocal, &localJSON,
		&lastScannedRaw, &updatedRaw,
	)
	if err != nil {
		return ItemRecord{}, err
	}
	if seasonNum.Valid {
		n := int(seasonNum.Int64)
		rec.SeasonNumber = &n
	}

	rec.HasLocalTrailer = hasLocal == 1
	_ = json.Unmarshal([]byte(provJSON), &rec.ProviderIds)
	_ = json.Unmarshal([]byte(remoteJSON), &rec.RemoteTrailers)
	_ = json.Unmarshal([]byte(localJSON), &rec.LocalTrailers)
	if rec.ProviderIds == nil {
		rec.ProviderIds = map[string]string{}
	}
	if rec.RemoteTrailers == nil {
		rec.RemoteTrailers = []RemoteTrailerRecord{}
	}
	if rec.LocalTrailers == nil {
		rec.LocalTrailers = []string{}
	}
	rec.LastScannedAt, _ = parseTime(lastScannedRaw)
	rec.UpdatedAt, _ = parseTime(updatedRaw)
	return rec, nil
}
