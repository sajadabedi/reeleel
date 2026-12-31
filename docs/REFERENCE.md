# Reeleel Technical Reference

This document covers architecture, configuration variables, operational modes, HTTP API usage, container networking, maintenance, and troubleshooting.

---

## Architecture

```mermaid
flowchart LR
    MS["Media Server API\n(Jellyfin, Emby, Plex, or Silo)"] <-->|"1. Scan Library Content\n5. Refresh Item"| SVC["Reeleel Service\n(Go + SQLite WAL)"]
    TMDB["TMDb API\n(Required for Plex / Fallback)"] -.->|"If RemoteTrailers empty"| SVC
    SVC -->|"2. Probe & Download"| YTDLP["yt-dlp"]
    YTDLP -->|"Stage .reeleel-tmp-*"| MEDIA["Shared Media Mount\n(/data/.../trailers/)"]
    SVC -->|"3. Validate Streams"| FFPROBE["ffprobe / ffmpeg"]
    FFPROBE -->|"4. Atomic Rename"| MEDIA
    API["Local HTTP API\n(127.0.0.1:7890)"] --> SVC
```

Reeleel runs as a single statically compiled Go binary (`CGO_ENABLED=0`) using embedded pure-Go SQLite (`WAL` mode), calling `yt-dlp` for candidate extraction/downloads and `ffprobe`/`ffmpeg` for stream copy/MP4 remuxing and media validation.

---

## Installer Options

### Interactive

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.10.1/scripts/install.sh | bash
```

### Noninteractive

```bash
NONINTERACTIVE=1 \
JELLYFIN_URL="http://jellyfin:8096" \
JELLYFIN_API_KEY="your-jellyfin-api-key" \
HOST_MEDIA_PATH="/path/to/media" \
MEDIA_PATH="/data" \
AUTO_DOWNLOAD_MODE="new" \
MAX_HEIGHT="1080" \
DOCKER_NETWORK="jellyfin_default" \
bash <(curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.10.1/scripts/install.sh)
```

For Emby installs, replace `JELLYFIN_URL` and `JELLYFIN_API_KEY` with `EMBY_URL` and `EMBY_API_KEY`. For Plex installs, replace them with `PLEX_URL`, `PLEX_TOKEN`, and `TMDB_API_KEY`. For Silo installs, replace them with `SILO_URL` and `SILO_API_KEY`. Rerunning the installer against an existing `INSTALL_DIR` preserves `SERVICE_API_TOKEN` and existing `.env` values unless explicitly overridden.

---

## Attaching to an Existing Media Server Docker Network

If `JELLYFIN_URL`, `EMBY_URL`, `PLEX_URL`, or `SILO_URL` uses a Docker service hostname such as `http://jellyfin:8096`, `http://emby:8096`, `http://plex:32400`, or `http://silo:8080`, attach Reeleel to your media server's Docker network without modifying its Compose file:

1. Inspect your media server container's network name (for example, `jellyfin` or `emby`):
   ```bash
   docker inspect jellyfin --format '{{range $k,$v := .NetworkSettings.Networks}}{{println $k}}{{end}}'
   ```
2. Pass `DOCKER_NETWORK=<network_name>` when running `scripts/install.sh`, or uncomment the external `networks` block in [docker-compose.example.yml](../docker-compose.example.yml).

---

## Windows path mapping

If Jellyfin runs directly on Windows and Reeleel runs in Docker Desktop using Linux containers, mount the media folder read-write and tell Reeleel how to translate the paths Jellyfin reports. Jellyfin can stay installed on Windows.

For a library under `D:\Media` on the same PC, use these settings in the example Compose file's `.env` with a build that includes path mapping. Keep your API key configured.

```dotenv
JELLYFIN_URL=http://host.docker.internal:8096
HOST_MEDIA_PATH=D:/Media
MEDIA_PATH=/data
MEDIA_PATH_MAPPINGS=D:/Media=/data
```

Recreate the container with `docker compose up -d` and run a scan. Reeleel will look for trailers for `D:\Media\Movies\Example\Example.mkv` in `/data/Movies/Example/trailers` (or `Trailers` for Plex). For Emby, Plex, or Silo, use that server's URL and key/token instead.

Separate multiple mappings with a semicolon. For example, with `MEDIA_PATH=/data` and `MEDIA_PATH_MAPPINGS=D:/Movies=/data/movies;E:/TV=/data/tv`, replace the single media mount with these two entries and keep the config mount.

```yaml
volumes:
  - "D:/Movies:/data/movies:rw"
  - "E:/TV:/data/tv:rw"
  - ./config:/config
```

Windows prefixes accept either slash style and match whole folders case-insensitively. The longest match wins. UNC paths such as `//nas/media=/data` work when the share is already mounted into the container. Every destination must be at or below `MEDIA_PATH`. Mapping only translates names, so Docker still needs write access to the files. Leave the setting empty when paths already match.

## Configuration Reference

| Variable | Default | Description |
| --- | --- | --- |
| `JELLYFIN_URL` | *(required for Jellyfin)* | Base URL of Jellyfin (`http://` or `https://`) |
| `JELLYFIN_API_KEY` | *(required for Jellyfin)* | Jellyfin API key |
| `EMBY_URL` | *(required for Emby)* | Base URL of Emby (`http://` or `https://`). Include any reverse-proxy path. A trailing `/emby` is optional. |
| `EMBY_API_KEY` | *(required for Emby)* | Emby API key from the server dashboard. |
| `PLEX_URL` | *(required for Plex)* | Base URL of Plex (`http://` or `https://`). |
| `PLEX_TOKEN` | *(required for Plex)* | Plex `X-Plex-Token`. |
| `SILO_URL` | *(required for Silo)* | Base URL of Silo (`http://` or `https://`). A trailing `/api/v2` is optional. |
| `SILO_API_KEY` | *(required for Silo)* | Unscoped Silo admin API key (required for full scanning, file listing, metadata refresh, and viewer trailer/language enrichment; `admin:catalog:paths` alone only grants catalog listing, capabilities, and lookup). Configure exactly one server pair (`JELLYFIN_*`, `EMBY_*`, `PLEX_*`, or `SILO_*`). |
| `MEDIA_PATH` | `/data` | Root of the mounted media inside Reeleel |
| `MEDIA_PATH_MAPPINGS` | *(optional)* | [Windows path mapping](#windows-path-mapping) for native Jellyfin, Emby, Plex, or Silo |
| `CONFIG_PATH` | `/config` | Persistent directory storing `trailers.db` (Jellyfin), `trailers-emby.db` (Emby), `trailers-plex.db` (Plex), or `trailers-silo.db` (Silo), and optional `cookies.txt` |
| `LISTEN_ADDR` | `:7890` | HTTP listen address inside the container |
| `SERVICE_API_TOKEN` | *(optional)* | Bearer token protecting `/api/v1/*` and `/metrics` |
| `STATUS_API_TOKEN` | *(optional)* | Read-only Bearer token granting access only to `GET /api/v1/status` and `GET /metrics` (requires `SERVICE_API_TOKEN` to be set; ideal for Homepage, Glance, Dashy, Uptime Kuma, and Prometheus without sharing admin credentials) |
| `TMDB_API_KEY` | *(required for Plex / optional otherwise)* | TMDb v3 API key or v4 bearer token used for Plex trailer discovery, localized discovery, `original` language resolution, and fallback when `RemoteTrailers` is empty |
| `WEBHOOK_SECRET` | *(optional)* | Dedicated secret for `/api/v1/webhooks/jellyfin` and `/api/v1/webhooks/plex` (header or Bearer; falls back to `SERVICE_API_TOKEN` for headers only). Set a dedicated `WEBHOOK_SECRET` for Plex `?secret=` webhook URLs—`SERVICE_API_TOKEN` is never accepted in query strings. |
| `HEALTHCHECK_PING_URL` | *(optional)* | Outbound push heartbeat URL (e.g. Healthchecks.io `https://hc-ping.com/<uuid>` or Uptime Kuma Push URL). Redacted from logs and status output. |
| `HEALTHCHECK_PING_INTERVAL` | `5m` | Interval between outbound `HEALTHCHECK_PING_URL` heartbeats (minimum `10s`) |
| `AUTO_DOWNLOAD_MODE` | `new` | Automatic behavior: `new` downloads only titles discovered after the baseline scan, `all` backfills every missing title, and `off` inventories without automatic jobs |
| `AUTO_DOWNLOAD` | *(legacy)* | Backward compatibility only: explicit `true` maps to `all`, explicit `false` maps to `off`; ignored when `AUTO_DOWNLOAD_MODE` is set |
| `SCAN_INTERVAL` | `30m` | Interval between automatic library scans (`0s` disables periodic scans) |
| `STARTUP_SCAN_DELAY` | `30s` | Delay before the initial startup scan |
| `CONCURRENCY` | `1` | Worker count (`1`–`4`; keep `1` on low-power hardware) |
| `MAX_HEIGHT` | `1080` | Maximum video resolution (`720` or `1080`) |
| `DOWNLOAD_DELAY` | `2m` | Minimum pause between consecutive YouTube downloads |
| `TRAILER_DIR_NAME` | `trailers` *(Plex: `Trailers`)* | Subdirectory name placed next to each item's files (defaults to `Trailers` for Plex to match case-sensitive Linux extras rules). When migrating an existing Jellyfin/Emby Linux library to Plex, rename existing lowercase `trailers/` directories to `Trailers/` (or explicitly set `TRAILER_DIR_NAME`). |
| `TRAILER_FILENAME` | `Official Trailer.mp4` | Base trailer filename (`best` mode filename, and fallback title label in `all` mode) |
| `TRAILER_DOWNLOAD_MODE` | `all` | Per-item trailer mode: `all` downloads every distinct remote trailer URL listed by your media server with unique filenames; `best` downloads only the single highest-scoring trailer |
| `TRAILER_LANGUAGES` | `en` | Ordered comma-separated preferred BCP-47 language tags and/or `original` (e.g., `de,en`, `pt-BR,en`, `original,en`) |
| `TRAILER_LANGUAGE_STRICT` | `false` | When `true`, reject candidates that do not match `TRAILER_LANGUAGES` (including unknown-language videos) instead of falling back |
| `SEASON_TRAILERS` | `false` | When `true`, also scan and download trailers per TV season (`Season XX/trailers/<Title> [<provider>-<id>].mp4` in `all` mode, or `TRAILER_FILENAME` in `best` mode); requires `TMDB_API_KEY` for automatic discovery |
| `COOKIES_FILE` | `/config/cookies.txt` | Optional Netscape cookies file passed to `yt-dlp` when present |
| `FILE_MODE` | `0644` | POSIX permission mode applied to downloaded trailers (octal `0001`–`0777`, e.g. `0644` or `0664`), or `none` to skip `chmod` (recommended for TrueNAS NFSv4 ACLs and non-POSIX shares) |
| `YTDLP_JS_RUNTIMES` | `auto` *(Docker: `quickjs`)* | JavaScript runtime(s) for `yt-dlp` YouTube EJS challenges: `auto` (detect `quickjs`, `deno`, `node`), `none`, or comma-separated `quickjs\|deno\|node\|bun[:/path]` |
| `COMMAND_TIMEOUT` | `15m` | Timeout per `yt-dlp` download invocation |
| `PROBE_TIMEOUT` | `45s` | Timeout per `ffprobe` validation invocation |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |
| `TZ` | `UTC` | Container timezone |

---

## Operational Modes

- **New-title mode (`AUTO_DOWNLOAD_MODE=new`, default)**: The first full scan establishes an inventory baseline without queueing the existing library. Later startup and periodic scans queue only library items that were not previously inventoried.
- **Full automatic backfill (`AUTO_DOWNLOAD_MODE=all`)**: Startup and periodic scans queue every missing trailer, newest library additions first (`DateCreated DESC`).
- **Inventory-only mode (`AUTO_DOWNLOAD_MODE=off`)**: Indexes library items and local trailers in SQLite without queuing downloads automatically.
- **Priority queue**: Manual downloads and webhook-triggered `ItemAdded` events jump to the front (`priority: 100`), followed by backfill items ordered newest `DateCreated` first.
- **One-off scan command**: Run `docker exec reeleel reeleel scan --all`, `--new`, or `--inventory`; add `--limit 10` to cap queued jobs and `--trailer-mode all|best` to override `TRAILER_DOWNLOAD_MODE` for that run.
- **Batch backfill API**: Call `POST /api/v1/scan` with `{"mode":"all"}` (optionally `"limit": 10`, `"trailer_download_mode": "all"|"best"`). Legacy `{"queue_missing":true}` still means full backfill. Passing `"dry_run": true` never queues jobs.
- **Manual/on-demand**: Inspect scored candidates at `GET /api/v1/items/{itemId}/candidates` and trigger `POST /api/v1/items/{itemId}/download`. Existing local trailers are preserved unless `"force": true` is explicitly set.
- **Webhook trigger (optional)**: Configure Jellyfin's Webhook plugin to `POST /api/v1/webhooks/jellyfin` on `ItemAdded`, or (when `PLEX_URL` is configured) Plex Webhooks to `POST /api/v1/webhooks/plex?secret=<WEBHOOK_SECRET>` (listens for `library.new` multipart events; requires a dedicated `WEBHOOK_SECRET` for `?secret=`), to trigger an immediate single-item scan without waiting for `SCAN_INTERVAL`.

---

## Multiple Remote Trailers (`TRAILER_DOWNLOAD_MODE`)

By default (`TRAILER_DOWNLOAD_MODE=all`), Reeleel downloads **every distinct remote trailer URL** listed in Jellyfin/Emby `RemoteTrailers` for each movie or series (while keeping `CONCURRENCY=1`, `DOWNLOAD_DELAY`, `ffprobe` validation, and media server item refreshes):

- **Deduplication by provider/video ID**: Duplicate URLs pointing to the same video (for example `youtube.com/watch?v=...` vs `youtu.be/...?si=...`, Vimeo `/video/<id>` vs `/<id>`, Dailymotion `dai.ly/<id>` vs `/video/<id>`, IMDb `/video/vi...`, or canonicalized direct HTTP(S) URLs) are collapsed before queuing and checked against existing local files.
- **Unique filenames**: In `all` mode, downloads are written as `<Sanitized Trailer Title> [<provider>-<id>].mp4` (for example `Official Trailer [youtube-8g18jFHCLXk].mp4` or `Teaser [vimeo-1084537].mp4`) inside `trailers/`, falling back to the stem of `TRAILER_FILENAME` when no remote trailer title is set.
- **Preserves existing trailers & supports rescans**: Pre-existing manual trailers (such as `Movie-trailer.mp4` or `Official Trailer.mp4`) and already-downloaded trailers (tracked in SQLite `downloaded_trailers` or recognized on disk by their `[<provider>-<id>]` filename token) are preserved untouched; rescans automatically add only missing or newly added remote trailers without re-downloading existing ones. Deleting a local trailer file repairs database drift on the next scan and re-queues only the missing file.
- **Failure isolation**: Each distinct trailer URL runs as its own queued job (`(jellyfin_item_id, trailer_key)`), so a dead, geo-blocked, or failed URL never blocks the remaining trailers for the same item.
- **TMDb fallback**: When `RemoteTrailers` has no valid entries and `TMDB_API_KEY` is configured, Reeleel falls back to selecting the best TMDb candidate (saved with its `[youtube-<id>]` filename token in `all` mode).
- **Single-trailer `best` mode**: Set `TRAILER_DOWNLOAD_MODE=best` (or pass `"trailer_download_mode": "best"` per scan/API call, or `--trailer-mode best` on `reeleel scan`) to download only the single highest-scoring candidate to `TRAILER_FILENAME` and skip any item that already has a local trailer.
- **API support**:
  - `POST /api/v1/scan` accepts `"trailer_download_mode": "all" | "best"` and returns `trailer_download_mode` and `missing_trailers_count`. In `all` mode, missing valid Jellyfin `RemoteTrailers` are queued directly without `yt-dlp` pre-probing or scoring (using `TRAILER_LANGUAGES` during download to choose YouTube multi-language audio tracks, or for TMDb fallback when `RemoteTrailers` is empty).
  - `GET /api/v1/items/{itemId}` returns `downloaded_trailers` and `active_jobs` arrays alongside `downloaded_trailer` and `active_job`.
  - `GET /api/v1/items/{itemId}/candidates?trailer_download_mode=all|best` probes and scores candidates, marking all non-rejected Jellyfin candidates `selected: true` in `all` mode (falling back to the top TMDb candidate if all Jellyfin links are rejected).
  - `POST /api/v1/items/{itemId}/download` queues all missing distinct remote trailers directly in `all` mode (returning `jobs`, `count`, `skipped_existing_count`, `skipped_active_count`, plus `job` for compatibility) or a single trailer in `best` mode / when `candidate_url` or `video_id` is specified.

---

## Language-Specific Trailers

In `best` mode (and during TMDb fallback when `RemoteTrailers` is empty), Reeleel picks one highest-scoring trailer per item according to `TRAILER_LANGUAGES` (default `en`), and also uses `TRAILER_LANGUAGES` in `all` mode to pick matching YouTube multi-language audio tracks during download:

- **Ordered preferences & fallbacks**: Set `TRAILER_LANGUAGES=de,en` to prefer German trailers and fall back to English (or the best available trailer) when no German match exists. Regional tags such as `pt-BR,en` prioritize `pt-BR` > `pt` > `pt-PT` > `en`.
- **Original title language (`original`)**: Use `TRAILER_LANGUAGES=original,en` to match each movie or series's own original language, resolved from TMDb `original_language` (when `TMDB_API_KEY` is set) or media server audio stream metadata.
- **Strict matching (`TRAILER_LANGUAGE_STRICT=true`)**: Skips downloading (permanent failure on the job) if no candidate matches `TRAILER_LANGUAGES` in either its native language or a YouTube multi-language audio track.
- **Localized TMDb + YouTube multi-audio**: When `TMDB_API_KEY` is configured, Reeleel queries TMDb's localized `/videos` endpoint (`language` & `include_video_language`) even when the media server's `RemoteTrailers` already contains a default trailer. During download, `yt-dlp` also targets the matched audio language track when a video provides multiple dubbed audio tracks.
- **Per-request API overrides**:
  - `GET /api/v1/items/{itemId}/candidates?languages=de,en&strict_language=true`
  - `POST /api/v1/items/{itemId}/download` with `{"languages":["de","en"],"strict_language":true}`

---

## Per-Season Trailers

Set `SEASON_TRAILERS=true` alongside `TMDB_API_KEY` to download and organize trailers per TV season:

- **Storage & media server support**: Each season trailer is saved inside the season's folder at `<SeriesDir>/Season XX/trailers/` (named `<Title> [<provider>-<id>].mp4` in `all` mode or `TRAILER_FILENAME`, default `Official Trailer.mp4`, in `best` mode), which Jellyfin and Emby index natively as season trailers.
- **TMDb discovery**: Media server metadata plugins usually do not populate `RemoteTrailers` on `Season` items, so Reeleel inherits the parent series's TMDb ID and queries `/tv/{series_id}/season/{season_number}/videos` (falling back to season-named videos on `/tv/{series_id}/videos` when season-level videos are absent).
- **Requirements & exclusions**: Only seasons backed by a real folder on disk (`LocationType != Virtual`) with a positive season number are auto-scanned; virtual seasons and `Season 0` (`Specials`) are skipped automatically.
- **Safe `AUTO_DOWNLOAD_MODE=new` rollout**: Enabling `SEASON_TRAILERS=true` on an existing `new`-mode library records a separate `season_baseline_completed` checkpoint on the first scan so old seasons are inventoried without flooding YouTube. Use `reeleel scan --all` (or `AUTO_DOWNLOAD_MODE=all`) to backfill missing seasons.

---

## Migrating Existing Inline Trailers

Reeleel always preserves existing inline trailers (such as `Movie (2020)-trailer.mkv` created by Trailarr or manual setups) and never moves files automatically during scans. If you want to organize existing root-level inline trailers into each title's `trailers/` folder, run the opt-in migration command—always preview with `--dry-run` first:

```bash
docker exec reeleel reeleel migrate --dry-run
docker exec reeleel reeleel migrate --apply
```

Optional flags: `--limit N` to cap the number of moved trailer files per run (recommended for large libraries in batches), and repeatable `--item-id <ITEM_ID>` to restrict migration to specific items. You can also call `POST /api/v1/trailers/migrate` directly (`dry_run` defaults to `false` when omitted).

- **What moves**: Root-level inline trailer videos matching the [Local Trailer Detection Rules](#local-trailer-detection-rules) (`*-trailer.<ext>`, `*.trailer.<ext>`, `*_trailer.<ext>`, `* trailer.<ext>`, `trailer.<ext>`) and their same-stem non-video sidecars (`.srt`, `.vtt`, `.ass`, `.ssa`, `.sub`, `.idx`, `.sup`, `.nfo`, `.bif`, and `.jpg`/`.jpeg`/`.png`/`.webp`/`.tbn` images including exact-stem, dotted, and `-thumb`/`-poster`/`-fanart` variants) are atomically renamed into `<mediaDir>/<TRAILER_DIR_NAME>/` with their original filenames preserved. Existing `Trailers/` directory casing is reused if present.
- **Safety guards**: Never overwrites an existing file at the destination (`skipped_conflict`), skips flat directories shared by multiple distinct titles (`skipped_shared_dir`, while allowing multi-version movies in one folder), skips symlinks (`skipped_symlink`), and skips items with active download jobs (`skipped_active_job`).
- **Sync & refresh**: Updates SQLite local trailer records and asks Jellyfin/Emby to refresh each affected item so stale root paths are cleared.

---

## HTTP API Examples

Load the generated token from `.env`:

```bash
TOKEN=$(grep '^SERVICE_API_TOKEN=' ~/docker/reeleel/.env | cut -d= -f2-)
BASE=http://127.0.0.1:7890
```

Health & readiness (unauthenticated):
```bash
curl -fsS "${BASE}/healthz"
curl -fsS "${BASE}/readyz"
```

Service status & Prometheus metrics (accept `STATUS_API_TOKEN` or `SERVICE_API_TOKEN`):
```bash
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/status"
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/metrics"
```

Dry-run scan:
```bash
curl -fsS -X POST \
  -H "Authorization: Bearer ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"dry_run":true}' \
  "${BASE}/api/v1/scan"
```

List items missing trailers:
```bash
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/items?missing=true"
```

Inspect scored candidates:
```bash
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/items/<ITEM_ID>/candidates"
```

Queue a specific candidate (pass `"force": true` to overwrite an existing trailer):
```bash
curl -fsS -X POST \
  -H "Authorization: Bearer ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"candidate_url":"https://www.youtube.com/watch?v=VIDEO_ID","force":false,"max_height":1080}' \
  "${BASE}/api/v1/items/<ITEM_ID>/download"
```

Batch backfill (cap at 5 queued trailer download jobs; caps items in `best` mode):
```bash
curl -fsS -X POST \
  -H "Authorization: Bearer ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"mode":"all","limit":5}' \
  "${BASE}/api/v1/scan"
```

Preview or apply inline trailer migration into `trailers/` (`dry_run` defaults to `false` if omitted; use `"limit"` to batch large libraries):
```bash
# Preview only
curl -fsS -X POST \
  -H "Authorization: Bearer ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"dry_run":true}' \
  "${BASE}/api/v1/trailers/migrate"

# Apply moves
curl -fsS -X POST \
  -H "Authorization: Bearer ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"dry_run":false,"limit":50}' \
  "${BASE}/api/v1/trailers/migrate"
```

List or cancel jobs, or resume a paused YouTube queue:
```bash
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/jobs"
curl -fsS -X DELETE -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/jobs/<JOB_ID>"
curl -fsS -X POST -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/youtube/resume"
```

OpenAPI 3.1 specification: [api/openapi.yaml](../api/openapi.yaml) (`GET /api/v1/openapi.yaml`).

---

## Monitoring & Homepage Dashboards

Reeleel exposes standard endpoints that work with every common self-hosted monitor and dashboard without extra plugins:

| Endpoint | Auth | Purpose |
| --- | --- | --- |
| `GET /healthz` | None | Process liveness probe (also used by Docker `HEALTHCHECK`) |
| `GET /readyz` | None | Readiness probe (`200` when DB, `MEDIA_PATH`, binaries/JS runtime, and media server are healthy; `503` otherwise) |
| `GET /api/v1/status` | `STATUS_API_TOKEN` or `SERVICE_API_TOKEN` | JSON snapshot for dashboards (Homepage, Glance, Dashy, Homarr) and JSON-query monitors |
| `GET /metrics` | `STATUS_API_TOKEN` or `SERVICE_API_TOKEN` | Prometheus text exposition format (0.0.4) |

> [!TIP]
> Set a dedicated `STATUS_API_TOKEN` (e.g., `openssl rand -hex 32`) when connecting dashboards or scrapers so they only have read-only access to `/api/v1/status` and `/metrics` and cannot trigger scans, downloads, or migrations.

### Uptime Kuma

- **Service health (pull):** Create an **HTTP(s)** monitor pointing to `http://<reeleel-host>:7890/readyz` (expects `200`).
- **YouTube block detection (pull):** Create an **HTTP(s) – Json Query** monitor pointing to `http://<reeleel-host>:7890/api/v1/status`, add header `{"Authorization": "Bearer <STATUS_API_TOKEN>"}`, set JSON Query to `$.youtube.status`, and Expected Value to `ok`.
- **Push heartbeat (no open port required):** Create a **Push** monitor in Uptime Kuma and set `HEALTHCHECK_PING_URL` to the Push URL (e.g. `https://kuma.example/api/push/<token>?status=up&msg=OK&ping=`). Reeleel pings on `HEALTHCHECK_PING_INTERVAL` (default `5m`) and sends `status=down` immediately if the database, media mount, or media server check fails.

### Healthchecks.io / Cronitor / Better Stack

Set `HEALTHCHECK_PING_URL` to your monitor's ping URL (for example `https://hc-ping.com/<uuid>`) and match `HEALTHCHECK_PING_INTERVAL` (default `5m`) to your check's period. When Reeleel's internal health check fails, it skips the heartbeat ping so your monitor's grace period alerts cleanly.

### Homepage (`gethomepage.dev`)

Use Homepage's built-in `customapi` widget against `GET /api/v1/status`:

```yaml
- Reeleel:
    icon: https://raw.githubusercontent.com/sajadabedi/reeleel/main/docs/assets/reeleel-icon.svg
    description: Automatic local trailers
    widget:
      type: customapi
      url: http://reeleel:7890/api/v1/status
      headers:
        Authorization: Bearer your-status-api-token
      mappings:
        - field: inventory.downloaded_trailers
          label: Downloaded
          format: number
        - field: jobs.failed
          label: Failed
          format: number
        - field: inventory.missing
          label: Missing
          format: number
        - field: config.auto_download_mode
          label: Mode
```

Bundled icon assets are available in [docs/assets/](assets/) (`reeleel-icon.svg`, `reeleel-icon.png`, `reeleel-icon-black.svg`, and `reeleel-icon-white.svg`), and the running HTTP server also serves unauthenticated `/favicon.svg` and `/favicon.ico` for dashboards that auto-fetch favicons.

Other useful `GET /api/v1/status` fields for **Homepage**, **Glance**, **Dashy**, or **Homarr**:
- `inventory.with_trailer` / `inventory.total` / `inventory.downloaded_bytes`
- `jobs.active` / `jobs.queued` / `jobs.completed` / `jobs.failed`
- `config.auto_download_mode` (`new`, `all`, `off`) / `config.trailer_download_mode` (`all`, `best`)
- `youtube.status` (`ok`, `rate_limited`, `blocked`)
- `scanner.last_scan_at` / `scanner.scanning`

### Prometheus / Grafana

Scrape `GET /metrics` with `STATUS_API_TOKEN`:

```yaml
scrape_configs:
  - job_name: reeleel
    static_configs:
      - targets: ["reeleel:7890"]
    authorization:
      type: Bearer
      credentials: your-status-api-token
```

Exported gauges include `reeleel_media_server_up`, `reeleel_inventory_items_total`, `reeleel_inventory_items{type}`, `reeleel_inventory_items_with_trailer`, `reeleel_inventory_items_missing_trailer`, `reeleel_downloaded_trailers_total`, `reeleel_downloaded_trailers_bytes`, `reeleel_jobs{state}`, `reeleel_jobs_active`, `reeleel_youtube_status{state}`, `reeleel_youtube_consecutive_failures`, `reeleel_scanner_scanning`, `reeleel_scanner_last_scan_timestamp_seconds`, and `reeleel_scanner_last_scan_error`.

---

## Local Trailer Detection Rules

Before queuing any download, Reeleel checks case-insensitively for existing local trailers:

- `trailers/*.mp4`, `trailers/*.mkv`, `trailers/*.webm`, `.m4v`, `.mov`, `.avi`, `.ts`, `.wmv`, `.flv`, `.mpg`, `.mpeg`
- `*-trailer.<ext>`
- `*.trailer.<ext>`
- `*_trailer.<ext>`
- `* trailer.<ext>`
- `trailer.<ext>`

Temporary staging files (`.reeleel-tmp-*`, `*.part`, `*.ytdl`) are ignored during detection and cleaned automatically on failure.

---

## Cookies & YouTube Rate-Limit Guidance

Reeleel's official Docker image bundles **`quickjs-ng`** (`qjs`) and sets `YTDLP_JS_RUNTIMES=quickjs` alongside the official `yt-dlp` release binary (which already embeds `yt-dlp-ejs`). `quickjs-ng` keeps idle RAM at **0 MB**, uses only ~1 MB on disk, and minimizes peak RAM spikes inside `mem_limit: 384m` compared to V8-based runtimes.

When YouTube returns `"Sign in to confirm you're not a bot"` or HTTP 429:
- **Global circuit breaker (no job exhaustion):** Reeleel pauses YouTube probes and downloads globally (`15m` → `30m` → `60m` → `2h` → `4h` on bot challenges, `5m` → `15m` → `30m` → `60m` on 429s) without burning individual job `attempt_count` retries or blocking non-YouTube downloads (such as Vimeo). After each cooldown, a single canary job tests YouTube before resuming the rest of the queue.
- **Separate status reporting:** `/healthz` and `/readyz` reflect service and binary/JS-runtime readiness (unaffected by YouTube blocks), while `GET /api/v1/status` reports `youtube.status` (`ok`, `rate_limited`, or `blocked`), `youtube.reason`, `youtube.cooldown_until`, and `dependencies.js_runtime`.
- **Automatic & manual resume:** Persisted YouTube backoff clears automatically if the JS runtime changes across an image upgrade or when `/config/cookies.txt` is added or updated; you can also clear it immediately via `POST /api/v1/youtube/resume`.

> [!WARNING]
> **YouTube Rate Limiting & Account Risk:** Large automated YouTube download batches can trigger HTTP 429 rate limits or `"Sign in to confirm you're not a bot"` checks. **Do not** export cookies from a primary or valuable personal Google/YouTube account—automated fetching with account cookies can lead to account flags or restrictions. Keep `CONCURRENCY=1` and `DOWNLOAD_DELAY` nonzero (default `2m`), and use `"limit"` for large initial backfills.

To provide optional cookies:
1. Export Netscape-format cookies from a dedicated disposable account.
2. Save the file to `./config/cookies.txt` (`chmod 600`), which maps to `/config/cookies.txt` inside the container.
3. Reeleel detects it automatically when present; cookies are never required for startup.

---

## Unraid

Use [unraid/reeleel.xml](../unraid/reeleel.xml) by copying it to `/boot/config/plugins/dockerMan/templates-user/my-reeleel.xml` on your Unraid flash drive and selecting `reeleel` under **Docker → Add Container → Select a template** (or configure `ghcr.io/sajadabedi/reeleel:latest` manually).

- **Permissions (`99:100`):** The template sets `--user 99:100` (`nobody:users`) via Extra Parameters so files in `/mnt/user/appdata/reeleel` and media shares match standard Unraid ownership.
- **Media path matching:** Ensure the container media mount target and `MEDIA_PATH` match the folder path Jellyfin, Emby, Plex, or Silo sees inside its own container (for example, `/data` or `/media`).
- **Networking:** Place Reeleel on the same custom Docker network as your media server to use container hostnames, or point `JELLYFIN_URL`/`EMBY_URL`/`PLEX_URL`/`SILO_URL` at your Unraid LAN IP.
- **API auth:** Unraid bridge port mappings bind on the host LAN IP rather than `127.0.0.1`; set `SERVICE_API_TOKEN` (e.g. `openssl rand -hex 32`) or remove the port mapping if you only need scheduled scans and `docker exec reeleel reeleel scan ...`.

---

## Upgrade, Backup, Restore & Uninstall

### Upgrade

```bash
cd ~/docker/reeleel
docker compose pull
docker compose up -d
```

### Backup & Restore

```bash
cd ~/docker/reeleel
docker compose stop
tar -czf ~/reeleel-backup-$(date +%F).tar.gz .env docker-compose.yml config/
docker compose start
```

Restore by unpacking into `~/docker/reeleel` and running `docker compose up -d`. Because local trailer files on disk are authoritative, starting from an empty database simply re-indexes existing trailers on the first scan.

### Uninstall

```bash
cd ~/docker/reeleel
docker compose down -v
rm -rf ~/docker/reeleel
```

Trailers saved inside your media library folders remain untouched.

---

## Security & Resource Profile

- Host port binds strictly to `127.0.0.1:7890` by default.
- Constant-time Bearer authentication (`SERVICE_API_TOKEN`) protects `/api/v1/*` and `/metrics`; an optional read-only `STATUS_API_TOKEN` grants access only to `GET /api/v1/status` and `GET /metrics`, while `/healthz` and `/readyz` stay unauthenticated for container probes.
- Runs as non-root `1000:1000`.
- Canonical path validation (`EvalSymlinks`) prevents writes or symlink traversal outside `MEDIA_PATH`.
- Configured secrets (`JELLYFIN_API_KEY`, `EMBY_API_KEY`, `PLEX_TOKEN`, `SILO_API_KEY`, `SERVICE_API_TOKEN`, `STATUS_API_TOKEN`, `TMDB_API_KEY`, `WEBHOOK_SECRET`, `HEALTHCHECK_PING_URL`) are redacted from logs, job errors, and status output.
- Multi-architecture container image supports `linux/amd64` and `linux/arm64` with `mem_limit: 384m` and stream copy / MP4 remuxing rather than routine video transcoding.

---

## Troubleshooting

- **`/readyz` reports `jellyfin: error: ...`, `emby: error: ...`, `plex: error: ...`, or `silo: error: ...`**: Check `JELLYFIN_URL`/`JELLYFIN_API_KEY`, `EMBY_URL`/`EMBY_API_KEY`, `PLEX_URL`/`PLEX_TOKEN`, or `SILO_URL`/`SILO_API_KEY`, and attach `DOCKER_NETWORK` if using a Compose service hostname. For Silo, use an unscoped admin API key—`admin:catalog:paths` alone does not grant access to item files, metadata refresh, or viewer enrichment endpoints.
- **Plex finds items but skips automatic downloads**: Plex does not expose remote trailer URLs; set `TMDB_API_KEY` and enable **Use local assets** in each Plex library's **Advanced** settings. On Linux, keep `TRAILER_DIR_NAME=Trailers` (the Plex default) and rename any existing lowercase `trailers/` folders from a prior Jellyfin/Emby setup to `Trailers/`.
- **`destination media directory is read-only`**: Confirm your media mount uses `:rw` and is writable by UID/GID `1000:1000` (or your configured `PUID`/`PGID`).
- **`chmod staged trailer (set FILE_MODE=none to skip): operation not permitted`**: On TrueNAS datasets with NFSv4 ACLs (`aclmode=restricted`) or non-POSIX shares, set `FILE_MODE=none` to skip `chmod` and let filesystem ACLs/umask control permissions.
- **YouTube bot check / HTTP 429**: Check `GET /api/v1/status` (`youtube` and `dependencies.js_runtime`). Reeleel pauses YouTube jobs globally without marking them permanently failed, continues non-YouTube downloads, and recovers automatically on cooldown expiry, image JS runtime upgrades, `/config/cookies.txt` updates, or `POST /api/v1/youtube/resume`. Use `"limit": 5` on `POST /api/v1/scan` for gradual backfills.
- **View logs**: `docker compose -f ~/docker/reeleel/docker-compose.yml logs -f`
