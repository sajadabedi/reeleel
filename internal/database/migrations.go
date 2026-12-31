package database

import (
	"context"
	"fmt"
	"time"
)

type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		name:    "initial_schema",
		sql: `
CREATE TABLE IF NOT EXISTS items (
	jellyfin_id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	type TEXT NOT NULL,
	production_year INTEGER NOT NULL DEFAULT 0,
	path TEXT NOT NULL,
	media_dir TEXT NOT NULL,
	provider_ids_json TEXT NOT NULL DEFAULT '{}',
	remote_trailers_json TEXT NOT NULL DEFAULT '[]',
	has_local_trailer INTEGER NOT NULL DEFAULT 0,
	local_trailers_json TEXT NOT NULL DEFAULT '[]',
	last_scanned_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_items_missing ON items(has_local_trailer, type, name);

CREATE TABLE IF NOT EXISTS jobs (
	id TEXT PRIMARY KEY,
	jellyfin_item_id TEXT NOT NULL,
	item_name TEXT NOT NULL,
	item_type TEXT NOT NULL,
	candidate_url TEXT NOT NULL DEFAULT '',
	youtube_video_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	force INTEGER NOT NULL DEFAULT 0,
	max_height INTEGER NOT NULL DEFAULT 1080,
	attempt_count INTEGER NOT NULL DEFAULT 0,
	max_attempts INTEGER NOT NULL DEFAULT 3,
	next_attempt_at TEXT NOT NULL,
	last_error TEXT NOT NULL DEFAULT '',
	last_error_class TEXT NOT NULL DEFAULT '',
	final_media_path TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'manual',
	created_at TEXT NOT NULL,
	started_at TEXT,
	completed_at TEXT,
	updated_at TEXT NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_active_item
	ON jobs(jellyfin_item_id)
	WHERE state IN ('queued','probing','downloading','validating','refreshing');

CREATE INDEX IF NOT EXISTS idx_jobs_state_next ON jobs(state, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_jobs_created_at ON jobs(created_at DESC);

CREATE TABLE IF NOT EXISTS downloaded_trailers (
	jellyfin_item_id TEXT PRIMARY KEY,
	youtube_video_id TEXT NOT NULL DEFAULT '',
	candidate_url TEXT NOT NULL DEFAULT '',
	final_media_path TEXT NOT NULL,
	width INTEGER NOT NULL DEFAULT 0,
	height INTEGER NOT NULL DEFAULT 0,
	duration_seconds REAL NOT NULL DEFAULT 0,
	video_codec TEXT NOT NULL DEFAULT '',
	audio_codec TEXT NOT NULL DEFAULT '',
	size_bytes INTEGER NOT NULL DEFAULT 0,
	downloaded_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS scan_metadata (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`,
	},
	{
		version: 2,
		name:    "job_priority_and_date_created",
		sql: `
ALTER TABLE items ADD COLUMN date_created TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN priority INTEGER NOT NULL DEFAULT 0;
ALTER TABLE jobs ADD COLUMN item_date_created TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_jobs_priority_queue
	ON jobs(state, priority DESC, item_date_created DESC, next_attempt_at ASC, created_at ASC);
`,
	},
	{
		version: 3,
		name:    "trailer_languages",
		sql: `
ALTER TABLE items ADD COLUMN original_title TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN languages_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE jobs ADD COLUMN strict_language INTEGER NOT NULL DEFAULT 0;
ALTER TABLE downloaded_trailers ADD COLUMN language TEXT NOT NULL DEFAULT '';
`,
	},
	{
		version: 4,
		name:    "season_metadata",
		sql: `
ALTER TABLE items ADD COLUMN series_id TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN series_name TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN season_number INTEGER;
CREATE INDEX IF NOT EXISTS idx_items_series_id ON items(series_id);
`,
	},
	{
		version: 5,
		name:    "multi_trailer_downloads",
		sql: `
ALTER TABLE jobs ADD COLUMN trailer_key TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN trailer_name TEXT NOT NULL DEFAULT '';
ALTER TABLE jobs ADD COLUMN download_mode TEXT NOT NULL DEFAULT 'best';
DROP INDEX IF EXISTS idx_jobs_active_item;
CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_active_item_trailer
	ON jobs(jellyfin_item_id, trailer_key)
	WHERE state IN ('queued','probing','downloading','validating','refreshing');

CREATE TABLE downloaded_trailers_v5 (
	jellyfin_item_id TEXT NOT NULL,
	trailer_key TEXT NOT NULL,
	provider TEXT NOT NULL DEFAULT '',
	video_id TEXT NOT NULL DEFAULT '',
	youtube_video_id TEXT NOT NULL DEFAULT '',
	candidate_url TEXT NOT NULL DEFAULT '',
	trailer_name TEXT NOT NULL DEFAULT '',
	final_media_path TEXT NOT NULL,
	language TEXT NOT NULL DEFAULT '',
	width INTEGER NOT NULL DEFAULT 0,
	height INTEGER NOT NULL DEFAULT 0,
	duration_seconds REAL NOT NULL DEFAULT 0,
	video_codec TEXT NOT NULL DEFAULT '',
	audio_codec TEXT NOT NULL DEFAULT '',
	size_bytes INTEGER NOT NULL DEFAULT 0,
	downloaded_at TEXT NOT NULL,
	PRIMARY KEY (jellyfin_item_id, trailer_key)
);

INSERT INTO downloaded_trailers_v5 (
	jellyfin_item_id, trailer_key, provider, video_id, youtube_video_id, candidate_url, trailer_name,
	final_media_path, language, width, height, duration_seconds, video_codec, audio_codec, size_bytes, downloaded_at
)
SELECT
	jellyfin_item_id,
	CASE
		WHEN youtube_video_id != '' THEN 'youtube:' || youtube_video_id
		WHEN candidate_url != '' THEN 'url:' || candidate_url
		ELSE 'path:' || final_media_path
	END,
	CASE WHEN youtube_video_id != '' THEN 'youtube' ELSE 'url' END,
	youtube_video_id,
	youtube_video_id,
	candidate_url,
	'',
	final_media_path,
	language,
	width,
	height,
	duration_seconds,
	video_codec,
	audio_codec,
	size_bytes,
	downloaded_at
FROM downloaded_trailers;

DROP TABLE downloaded_trailers;
ALTER TABLE downloaded_trailers_v5 RENAME TO downloaded_trailers;
CREATE INDEX IF NOT EXISTS idx_downloaded_trailers_item ON downloaded_trailers(jellyfin_item_id, downloaded_at DESC);
`,
	},
	{
		version: 6,
		name:    "permanent_failure_indexes",
		sql: `
CREATE INDEX IF NOT EXISTS idx_jobs_permanent_failures
	ON jobs(jellyfin_item_id, trailer_key)
	WHERE state = 'failed' AND last_error_class = 'permanent';
CREATE INDEX IF NOT EXISTS idx_jobs_item_trailer_terminal
	ON jobs(jellyfin_item_id, trailer_key)
	WHERE state IN ('completed', 'failed');
`,
	},
}

func (d *DB) migrate(ctx context.Context) error {
	const createTable = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	applied_at TEXT NOT NULL
);`
	if _, err := d.sql.ExecContext(ctx, createTable); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	var currentVersion int
	if err := d.sql.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&currentVersion); err != nil {
		return fmt.Errorf("query current migration version: %w", err)
	}

	for _, m := range migrations {
		if m.version <= currentVersion {
			continue
		}
		tx, err := d.sql.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("execute migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.ExecContext(
			ctx,
			"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
			m.version, m.name, formatTime(time.Now().UTC()),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}
