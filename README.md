<p align="center">
  <img src="docs/assets/cover.jpeg" alt="Reeleel" />
</p>

<h1 align="center">Reeleel</h1>

<p align="center">
  <strong>Lightweight, automatic local trailers for Jellyfin and Emby.</strong>
</p>

<p align="center">
  <a href="https://github.com/sajadabedi/reeleel/releases/latest"><img src="https://img.shields.io/github/v/release/sajadabedi/reeleel?sort=semver&label=release&color=21537c" alt="Latest release" /></a>
  <a href="https://github.com/sajadabedi/reeleel/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/sajadabedi/reeleel/ci.yml?branch=main&label=CI" alt="CI status" /></a>
  <a href="https://github.com/sajadabedi/reeleel/pkgs/container/reeleel"><img src="https://img.shields.io/badge/arch-amd64%20%7C%20arm64-21537c?logo=docker&logoColor=white" alt="Supported architectures: amd64 and arm64" /></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/sajadabedi/reeleel?logo=go&logoColor=white&color=00ADD8" alt="Go version" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/sajadabedi/reeleel?color=21537c" alt="MIT License" /></a>
</p>

<p align="center">
  <a href="#quick-start">Quick Start</a> ·
  <a href="#how-it-works">How It Works</a> ·
  <a href="docs/REFERENCE.md">Technical Reference</a> ·
  <a href="https://github.com/sajadabedi/reeleel/releases">Releases</a>
</p>

---

Reeleel scans your Jellyfin or Emby library, downloads official trailers for newly added titles (or your whole library on demand), and saves them alongside your media. It runs on a Raspberry Pi, mini PC, or NAS.

## Why Reeleel

- **Lightweight:** Single Go service with embedded SQLite and near-zero idle usage.
- **No transcoding:** Stream-copies trailers straight to `.mp4` on a schedule (or via Jellyfin webhook).
- **Safe by default:** Baselines your library first, preserves existing local trailers, and never touches your media.
- **All remote trailers or best pick:** Downloads every distinct remote trailer URL listed by your media server (`TRAILER_DOWNLOAD_MODE=all`, default) with unique filenames, or picks the single best trailer (`best`).
- **Language-aware:** Picks preferred trailer languages and YouTube audio tracks via `TRAILER_LANGUAGES` ([reference](docs/REFERENCE.md)).
- **Native layout:** Saves trailers inside `trailers/` beside your media (e.g. `Official Trailer [youtube-...].mp4`) and refreshes titles automatically.

---

## Quick start

### Option 1: Install with an LLM (recommended)

Paste this prompt into an AI coding agent (Claude Code, Codex, etc.) on your media server host:

```text
Install Reeleel from https://github.com/sajadabedi/reeleel for my media server and verify it's running.
```

### Option 2: One-line installer

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.7.0/scripts/install.sh | bash
```

Checks your system, prompts for your media server (Jellyfin or Emby), URL, API key, and media folder, and starts Reeleel in the background with safe defaults.

### Option 3: Docker Compose

Create a `docker-compose.yml` with your media server details and media folder:

```yaml
services:
  reeleel:
    image: ghcr.io/sajadabedi/reeleel:v0.7.0
    container_name: reeleel
    restart: unless-stopped
    user: "1000:1000"
    mem_limit: 384m
    environment:
      JELLYFIN_URL: http://jellyfin:8096
      JELLYFIN_API_KEY: your-jellyfin-api-key
    volumes:
      - /path/to/your/media:/data:rw
      - ./config:/config
    ports:
      - "127.0.0.1:7890:7890"
```

Then run `docker compose up -d`. For Emby, replace `JELLYFIN_URL` and `JELLYFIN_API_KEY` with `EMBY_URL` and `EMBY_API_KEY` (see [.env.example](.env.example) and [docker-compose.example.yml](docker-compose.example.yml)). By default, Reeleel inventories your existing library without backfilling it, then automatically downloads 1080p trailers for titles added afterward with polite pacing.

> [!TIP]
> Make sure the container path on the right side of your media volume (`/data` above) matches the folder path your media server sees inside its own container.

Running on Unraid? See the [Unraid notes](docs/REFERENCE.md#unraid) and ready-to-use [Docker template](unraid/reeleel.xml).

---

## Getting an API key

### Jellyfin

1. Open Jellyfin as an administrator.
2. Go to **Dashboard** → **API Keys**.
3. Click **+** to create a key, name it `Reeleel`, and save.
4. Paste that key into `JELLYFIN_API_KEY` (or when the installer prompts for it).

### Emby

1. Create an [Emby API key](https://dev.emby.media/doc/restapi/API-Key-Authentication.html) from the server dashboard and set `EMBY_URL` and `EMBY_API_KEY` (or select `emby` when the installer prompts for it).
2. Reeleel checks Emby for new titles on its scan schedule; Emby may pick up saved trailers on its next library scan.
3. Set `TMDB_API_KEY` to discover trailers for titles with no trailer link in Emby, and `SEASON_TRAILERS=true` for per-season trailers.

---

## How it works

1. **Builds a safe baseline:** The first scan records your current library without queueing hundreds of old titles.
2. **Watches automatically:** Scans shortly after startup and every 30 minutes. Jellyfin can also trigger scans via webhook.
3. **Downloads & validates:** Fetches one 1080p trailer at a time, validates streams with `ffprobe`, deduplicates by provider/video ID, and adds missing trailers without overwriting existing ones.
4. **Refreshes the title:** Moves the finished file into place atomically and asks the media server to refresh the title.

### Auto-download modes

Set `AUTO_DOWNLOAD_MODE` to control automatic behavior (default: `new`):

| Mode | Behavior |
| --- | --- |
| `new` | Baseline existing library, then download trailers only for newly discovered titles *(default)* |
| `all` | Automatically backfill every title missing a trailer (newest additions first) |
| `off` | Keep inventory updated without queuing automatic downloads |

You can also trigger one-off scans against the running container:

```bash
docker exec reeleel reeleel scan --all
docker exec reeleel reeleel scan --all --limit 10
docker exec reeleel reeleel scan --all --trailer-mode best
docker exec reeleel reeleel scan --new
docker exec reeleel reeleel scan --inventory
```

### Where trailers are saved

Trailers are placed next to each item's files in a `trailers/` folder, which Jellyfin and Emby recognize natively. By default (`TRAILER_DOWNLOAD_MODE=all`), Reeleel downloads all distinct remote trailer URLs listed for each item using unique filenames while preserving any existing local trailers:

```text
Your Content Folder/
  ...your files
  trailers/
    Official Trailer [youtube-8g18jFHCLXk].mp4
    Teaser Trailer [vimeo-1084537].mp4
```

Set `TRAILER_DOWNLOAD_MODE=best` to download only a single highest-scoring `Official Trailer.mp4` per item ([reference](docs/REFERENCE.md#multiple-remote-trailers-trailer_download_mode)). To also download trailers per TV season (`Season 01/trailers/...`), set `SEASON_TRAILERS=true` with a `TMDB_API_KEY` ([reference](docs/REFERENCE.md#per-season-trailers)).

Already have inline `*-trailer` files (e.g., from Trailarr)? Reeleel detects them as-is without touching them, or you can move them into `trailers/` on demand with `reeleel migrate --dry-run` / `--apply` ([reference](docs/REFERENCE.md#migrating-existing-inline-trailers)).

---

## YouTube rate limits & cookies

Reeleel downloads one trailer at a time and pauses 2 minutes between YouTube downloads (with automatic cooldown on rate limits) so large libraries fill in gently.

> [!WARNING]
> If you choose to supply YouTube cookies for trickier downloads, **never use cookies from your main personal Google account**—use a dedicated throwaway account instead.

---

## Technical reference

Full documentation—all environment variables, manual candidate selection, the HTTP API ([OpenAPI 3.1](api/openapi.yaml)), Jellyfin webhooks, Docker networking, backups, and troubleshooting—lives in **[docs/REFERENCE.md](docs/REFERENCE.md)**.

## License

[MIT License](LICENSE) © 2026 Sajjad Abedi
