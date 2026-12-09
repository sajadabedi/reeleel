<p align="center">
  <img src="docs/assets/cover.jpeg" alt="Reeleel" />
</p>

<h1 align="center">Reeleel</h1>

<p align="center">
  <strong>Lightweight, automatic local trailers for your Jellyfin library.</strong>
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

Reeleel watches your Jellyfin library, quietly downloads official trailers for newly added titles (or your whole library on demand), and saves them right next to your files so Jellyfin picks them up automatically.

Written in Go with embedded SQLite, it uses **very little RAM and CPU**—no separate database, no video transcoding, and download tools only run briefly during an active download. Runs effortlessly on a Raspberry Pi, mini PC, or NAS.

## Why Reeleel

- **Low memory footprint:** Runs as a single lightweight Go service with embedded SQLite (capped at `384 MB` RAM, and tiny at idle since download tools only run on demand).
- **Easy on CPU:** Stream-copies trailers into `.mp4` without transcoding and sleeps between 30-minute scans (or reacts instantly via optional Jellyfin webhook).
- **Safe by default:** Baselines your existing library first without mass-downloading old items, skips existing trailers, and leaves your media files untouched.
- **Language-aware:** Configure `TRAILER_LANGUAGES` (such as `de,en` or `original,en`) and optional `TRAILER_LANGUAGE_STRICT` to prefer localized TMDb trailers and YouTube multi-language audio tracks (see [docs/REFERENCE.md](docs/REFERENCE.md)).
- **Jellyfin-native:** Saves trailers into `trailers/Official Trailer.mp4` beside your media and refreshes the item in Jellyfin right away.

---

## Quick start

### Option 1: One-line installer (recommended)

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.2.0/scripts/install.sh | bash
```

Checks your system, prompts for your Jellyfin URL, API key, and media folder, and starts Reeleel in the background with safe defaults.

### Option 2: Docker Compose

Create a `docker-compose.yml` with your Jellyfin details and media folder:

```yaml
services:
  reeleel:
    image: ghcr.io/sajadabedi/reeleel:v0.2.0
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

Then run `docker compose up -d`. By default, Reeleel inventories your existing library without backfilling it, then automatically downloads 1080p trailers for titles added afterward with polite pacing.

> [!TIP]
> Make sure the container path on the right side of your media volume (`/data` above) matches the folder path Jellyfin sees inside its own container.

---

## Getting a Jellyfin API key

1. Open Jellyfin as an administrator.
2. Go to **Dashboard** → **API Keys**.
3. Click **+** to create a key, name it `Reeleel`, and save.
4. Paste that key into `JELLYFIN_API_KEY` (or when the installer prompts for it).

---

## How it works

1. **Builds a safe baseline:** The first scan records your current library without queueing hundreds of old titles.
2. **Watches automatically:** Scans shortly after startup and every 30 minutes (or on demand via webhook/CLI/API).
3. **Downloads & validates:** Fetches one 1080p trailer at a time, validates streams with `ffprobe`, and skips anything that already has a local trailer.
4. **Refreshes Jellyfin:** Moves the finished file into place atomically and triggers a Jellyfin refresh so the trailer button appears immediately.

### Auto-download modes

Set `AUTO_DOWNLOAD_MODE` to control automatic behavior (default: `new`):

| Mode | Behavior |
| --- | --- |
| `new` | Baseline existing library, then download trailers only for newly discovered titles *(default)* |
| `all` | Automatically backfill every title missing a trailer (newest Jellyfin additions first) |
| `off` | Keep inventory updated without queuing automatic downloads |

You can also trigger one-off scans against the running container:

```bash
docker exec reeleel reeleel scan --all
docker exec reeleel reeleel scan --all --limit 10
docker exec reeleel reeleel scan --new
docker exec reeleel reeleel scan --inventory
```

### Where trailers are saved

Trailers are placed next to each item's files in a `trailers/` folder, which Jellyfin recognizes natively:

```text
Your Content Folder/
  ...your files
  trailers/
    Official Trailer.mp4
```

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
