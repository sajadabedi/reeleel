# Reeleel

Lightweight, self-hosted trailer downloader service for **Jellyfin**.

Reeleel treats Jellyfin as the sole source of truth for your movie and series library, discovers trailer candidates from Jellyfin's `RemoteTrailers` metadata (with optional TMDb fallback), scores them deterministically, downloads them with `yt-dlp`, validates them with `ffprobe`, stores standard local trailer files directly alongside your media, and triggers a Jellyfin item refresh.

## Why It Exists

Most trailer automation tools assume you run Radarr, Sonarr, Redis, PostgreSQL, or heavy metadata suites. If you already curate your library directly in Jellyfin—especially on low-power hardware like a **Raspberry Pi 4B (4 GB RAM)**—you should not need an entire `*arr` stack just to populate `trailers/Official Trailer.mp4`.

Reeleel is a single small Go binary paired with `yt-dlp`, `ffmpeg`/`ffprobe`, and embedded SQLite (pure Go, no CGO, no external database or queue).

---

## Architecture

```mermaid
flowchart LR
    JF["Jellyfin API\n(MediaBrowser Token Auth)"] <-->|"1. Scan Movies & Series\n5. POST /Items/{id}/Refresh"| SVC["Reeleel Service\n(Go + SQLite WAL)"]
    TMDB["TMDb API\n(Optional Fallback)"] -.->|"If RemoteTrailers empty"| SVC
    SVC -->|"2. Probe & Download"| YTDLP["yt-dlp"]
    YTDLP -->|"Stage .reeleel-tmp-*"| MEDIA["Shared Media Mount\n(/data/.../trailers/)"]
    SVC -->|"3. Validate Streams"| FFPROBE["ffprobe / ffmpeg"]
    FFPROBE -->|"4. Atomic Rename"| MEDIA
    API["Local HTTP API\n(127.0.0.1:7890)"] --> SVC
```

---

## Quick Start

Run the one-line installer on your Linux server:

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.1.0/scripts/install.sh | bash
```

The installer verifies Docker & Docker Compose, detects `amd64`/`arm64`, writes `.env` (`chmod 600`) and a pinned `docker-compose.yml`, generates a `SERVICE_API_TOKEN`, starts the container, and checks `/healthz` and `/readyz`.

---

## Installation via Script

### Interactive Mode

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.1.0/scripts/install.sh | bash
```

You will be prompted for:
- Install directory (default: `~/docker/reeleel`)
- Jellyfin URL (e.g. `http://jellyfin:8096` or `http://192.168.1.10:8096`)
- Jellyfin API Key (entered silently, never printed)
- Host media path (default: `/mnt/media`)
- Container media path (default: `/data` — must match Jellyfin's view of that library)
- Automatic downloads (`true`/`false`, default: `false`)
- Max trailer resolution (`720` or `1080`, default: `1080`)
- Optional external Docker network name if Jellyfin uses container DNS

### Noninteractive Mode

Ideal for automated provisioning or another setup agent:

```bash
NONINTERACTIVE=1 \
JELLYFIN_URL="http://jellyfin:8096" \
JELLYFIN_API_KEY="your-jellyfin-api-key" \
HOST_MEDIA_PATH="/mnt/media" \
MEDIA_PATH="/data" \
AUTO_DOWNLOAD="false" \
MAX_HEIGHT="1080" \
DOCKER_NETWORK="jellyfin_default" \
bash <(curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.1.0/scripts/install.sh)
```

Rerunning the script against an existing `INSTALL_DIR` preserves `SERVICE_API_TOKEN` and existing `.env` defaults safely.

---

## Docker Compose Example

See [docker-compose.example.yml](docker-compose.example.yml) and [.env.example](.env.example):

```yaml
services:
  reeleel:
    image: ghcr.io/sajadabedi/reeleel:v0.1.0
    container_name: reeleel
    restart: unless-stopped
    user: "1000:1000"
    environment:
      JELLYFIN_URL: http://jellyfin:8096
      JELLYFIN_API_KEY: ${JELLYFIN_API_KEY}
      MEDIA_PATH: /data
      CONFIG_PATH: /config
      SERVICE_API_TOKEN: ${SERVICE_API_TOKEN}
      AUTO_DOWNLOAD: "false"
      SCAN_INTERVAL: 30m
      STARTUP_SCAN_DELAY: 30s
      CONCURRENCY: "1"
      MAX_HEIGHT: "1080"
      DOWNLOAD_DELAY: 2m
      TZ: Europe/London
    volumes:
      - /mnt/media:/data:rw
      - ./config:/config
    ports:
      - "127.0.0.1:7890:7890"
    mem_limit: 384m
```

### Attaching to an Existing Jellyfin Docker Network

If `JELLYFIN_URL` uses a Compose service name like `http://jellyfin:8096`, Reeleel should share Jellyfin's Docker network without modifying Jellyfin's Compose file:

1. Find Jellyfin's network name:
   ```bash
   docker inspect jellyfin --format '{{range $k,$v := .NetworkSettings.Networks}}{{println $k}}{{end}}'
   ```
2. Pass `DOCKER_NETWORK=<network_name>` to `install.sh`, or add `networks: [media_net]` (`external: true`) to Reeleel's `docker-compose.yml`.

---

## Creating a Jellyfin API Key

1. Open Jellyfin Web UI as an administrator.
2. Go to **Dashboard** -> **API Keys**.
3. Click **+ (Add API Key)**.
4. Set Application Name to `Reeleel` and save.
5. Copy the generated token into `JELLYFIN_API_KEY`.

Reeleel authenticates using standard `Authorization: MediaBrowser ... Token="<key>"` headers rather than legacy query parameters.

---

## Configuration Reference

| Variable | Default | Description |
| --- | --- | --- |
| `JELLYFIN_URL` | *(required)* | Base URL of Jellyfin (`http://` or `https://`) |
| `JELLYFIN_API_KEY` | *(required)* | Jellyfin API key |
| `MEDIA_PATH` | `/data` | Container path matching Jellyfin's media root |
| `CONFIG_PATH` | `/config` | Directory holding `trailers.db` and optional `cookies.txt` |
| `LISTEN_ADDR` | `:7890` | HTTP listen address inside container |
| `SERVICE_API_TOKEN` | *(optional)* | Bearer token protecting `/api/v1/*` |
| `TMDB_API_KEY` | *(optional)* | Optional TMDb v3 key or v4 bearer token when `RemoteTrailers` is empty |
| `WEBHOOK_SECRET` | *(optional)* | Dedicated secret for `/api/v1/webhooks/jellyfin` (defaults to `SERVICE_API_TOKEN`) |
| `AUTO_DOWNLOAD` | `false` | Automatically queue missing items during startup/periodic scans |
| `SCAN_INTERVAL` | `30m` | Interval between automatic scans (`0s` disables periodic scans) |
| `STARTUP_SCAN_DELAY` | `30s` | Delay before the initial startup scan |
| `CONCURRENCY` | `1` | Worker count (`1`–`4`; keep `1` on Raspberry Pi) |
| `MAX_HEIGHT` | `1080` | Maximum video height (`720` or `1080`) |
| `DOWNLOAD_DELAY` | `2m` | Minimum delay between consecutive YouTube downloads |
| `TRAILER_DIR_NAME` | `trailers` | Subdirectory inside each movie/series folder |
| `TRAILER_FILENAME` | `Official Trailer.mp4` | Final filename placed inside `TRAILER_DIR_NAME` |
| `COOKIES_FILE` | `/config/cookies.txt` | Optional Netscape cookies file passed to `yt-dlp` if present |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |
| `TZ` | `UTC` | Container timezone |

---

## Automatic vs. Manual, Backfill, and Webhook Modes

- **Automatic scan (`AUTO_DOWNLOAD=true`)**: Runs after `STARTUP_SCAN_DELAY` and every `SCAN_INTERVAL`, discovers movies/series missing local trailers, and queues the highest-scoring candidate one at a time.
- **Inventory-only scan (`AUTO_DOWNLOAD=false`, default)**: Syncs Jellyfin items and local trailer presence into SQLite without queuing downloads until you trigger a backfill or manual download.
- **Batch backfill**: Trigger `POST /api/v1/scan` with `{"queue_missing": true}` (optionally with `"limit": 10` to pace large libraries). Defaults to dry-run (`queue_missing` inherits `AUTO_DOWNLOAD` unless specified, and `"dry_run": true` always prevents queuing).
- **Manual/on-demand**: Inspect scored candidates via `GET /api/v1/items/{itemId}/candidates`, then queue any candidate via `POST /api/v1/items/{itemId}/download`. Existing manual trailers are never overwritten unless `"force": true` is explicitly passed.
- **Webhook trigger (optional)**: Point Jellyfin's Webhook plugin at `POST /api/v1/webhooks/jellyfin` (`ItemAdded` notification) to immediately scan the added item without waiting for `SCAN_INTERVAL`. Polling remains active even if webhooks are not configured.

---

## API Examples

Load your generated token from `.env`:

```bash
TOKEN=$(grep '^SERVICE_API_TOKEN=' ~/docker/reeleel/.env | cut -d= -f2-)
BASE=http://127.0.0.1:7890
```

Check liveness and readiness (unauthenticated):
```bash
curl -fsS "${BASE}/healthz"
curl -fsS "${BASE}/readyz"
```

Inspect service status:
```bash
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/status"
```

Run a dry-run library scan:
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

Inspect scored candidates for an item:
```bash
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/items/<ITEM_ID>/candidates"
```

Queue a specific trailer download (or pass `"force": true` to replace an existing trailer):
```bash
curl -fsS -X POST \
  -H "Authorization: Bearer ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"candidate_url":"https://www.youtube.com/watch?v=VIDEO_ID","force":false,"max_height":1080}' \
  "${BASE}/api/v1/items/<ITEM_ID>/download"
```

Queue a small batch backfill (first 5 missing items):
```bash
curl -fsS -X POST \
  -H "Authorization: Bearer ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"queue_missing":true,"limit":5}' \
  "${BASE}/api/v1/scan"
```

Inspect or cancel jobs:
```bash
curl -fsS -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/jobs"
curl -fsS -X DELETE -H "Authorization: Bearer ${TOKEN}" "${BASE}/api/v1/jobs/<JOB_ID>"
```

Full OpenAPI 3.1 spec is available at [api/openapi.yaml](api/openapi.yaml) and `GET /api/v1/openapi.yaml`.

---

## Media Naming & Local Trailer Detection

Movies and Series follow Jellyfin's standard local trailer layout:

```text
/data/Movies/Movie Name (2025)/Movie Name (2025).mkv
  -> /data/Movies/Movie Name (2025)/trailers/Official Trailer.mp4

/data/Shows/Show Name (2025)/
  -> /data/Shows/Show Name (2025)/trailers/Official Trailer.mp4
```

Before queuing anything, Reeleel checks case-insensitively for existing local trailers matching:
- `trailers/*.mp4`, `trailers/*.mkv`, `trailers/*.webm`, `.m4v`, `.mov`, etc.
- `*-trailer.<ext>`
- `*.trailer.<ext>`
- `*_trailer.<ext>`
- `* trailer.<ext>`
- `trailer.<ext>`

Temporary staging files (`.reeleel-tmp-*`, `*.part`, `*.ytdl`) are ignored during detection and cleaned automatically on failure.

---

## Cookies & YouTube Caveats

> [!WARNING]
> **YouTube Rate Limiting & Account Risk:** Large automated YouTube download batches from a residential or VPS IP can trigger YouTube HTTP 429 rate limits or `"Sign in to confirm you're not a bot"` challenges. **Do not** casually export cookies from your primary/valuable personal Google/YouTube account—automated fetching with account cookies can lead to account flags or restrictions. Keep `DOWNLOAD_DELAY` nonzero (default `2m`) and `CONCURRENCY=1`, and use `limit` during initial library backfills.

If you choose to provide cookies for `yt-dlp`:
1. Export Netscape-format cookies from a dedicated disposable account.
2. Save them to `./config/cookies.txt` (mounted inside the container at `/config/cookies.txt`, mode `600`).
3. Reeleel detects `/config/cookies.txt` automatically when present; cookies are never required for startup or normal non-gated sources.

---

## Upgrade

Re-run the installer (or pull the new pinned tag and recreate the container):

```bash
cd ~/docker/reeleel
# Option A: pull updated tag in docker-compose.yml
docker compose pull
docker compose up -d

# Option B: re-run installer targeting a newer tag
IMAGE_TAG=v0.1.0 curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.1.0/scripts/install.sh | bash
```

---

## Backup & Restore

All service state lives in `./config` (`trailers.db`, WAL files, and optional `cookies.txt`) alongside `.env` and `docker-compose.yml`. Downloaded trailers live directly in your media library directories.

To back up:
```bash
cd ~/docker/reeleel
docker compose stop
tar -czf ~/reeleel-backup-$(date +%F).tar.gz .env docker-compose.yml config/
docker compose start
```

To restore, extract the archive into `~/docker/reeleel` and run `docker compose up -d`. Because filesystem trailers remain authoritative, even starting with a fresh database will cleanly re-index existing trailers on the first scan.

---

## Troubleshooting

- **`/readyz` reports `jellyfin: error: ...`**: Verify `JELLYFIN_URL`, `JELLYFIN_API_KEY`, and whether Reeleel needs `DOCKER_NETWORK` to reach a `jellyfin` container hostname.
- **`destination media directory is read-only`**: Ensure `/mnt/media` is mounted `:rw` and UID/GID `1000:1000` (or your `PUID`/`PGID`) owns or has write permissions on the movie/series folders.
- **YouTube bot check / HTTP 429**: Reeleel automatically activates exponential backoff and a global YouTube cooldown. Space out large backfills with `POST /api/v1/scan {"queue_missing":true,"limit":5}`.
- **View live structured logs**: `docker compose -f ~/docker/reeleel/docker-compose.yml logs -f`

---

## Uninstall

```bash
cd ~/docker/reeleel
docker compose down -v
rm -rf ~/docker/reeleel
```

Trailers already placed in your media folders remain intact unless you delete them manually.

---

## Security Model

- Binds to `127.0.0.1:7890` on the host by default (not exposed to LAN/WAN unless you change port binding).
- All `/api/v1/*` routes enforce constant-time Bearer token verification when `SERVICE_API_TOKEN` is configured.
- Runs as non-root UID/GID `1000:1000`.
- Path canonicalization (`EvalSymlinks`) ensures Reeleel never writes outside `MEDIA_PATH` and refuses to follow symlinks pointing outside `MEDIA_PATH`.
- Secrets (`JELLYFIN_API_KEY`, `SERVICE_API_TOKEN`, `TMDB_API_KEY`, `WEBHOOK_SECRET`) are redacted from logs, job error messages, and API status payloads.

---

## ARM64 / Raspberry Pi 4B Notes & Resource Expectations

- Published multi-architecture image supports both `linux/amd64` and `linux/arm64` (`ghcr.io/sajadabedi/reeleel:v0.1.0`).
- Pure-Go binary (`CGO_ENABLED=0`) with `modernc.org/sqlite` keeps idle memory low and idle CPU effectively zero between scans.
- `CONCURRENCY=1` + `mem_limit: 384m` fits comfortably on a 4 GB Raspberry Pi 4B alongside Jellyfin because `yt-dlp` + `ffmpeg` prefer stream copy / MP4 remuxing (`-S res:1080,vcodec:h264,acodec:aac`) instead of video re-encoding.
- Target RAM footprint for the Go server process: `< 30 MB` idle; container memory peak stays below `384 MB` during remuxing.

---

## License

[MIT](LICENSE) © 2026 Sajjad Abedi
