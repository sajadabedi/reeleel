<p align="center">
  <img src="docs/assets/cover.jpeg" alt="Reeleel" />
</p>

<h1 align="center">Reeleel</h1>

<p align="center">
  <strong>Lightweight, automatic local trailers for Jellyfin, Emby, Plex, and Silo.</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Jellyfin-00A4DC?style=for-the-badge&logo=jellyfin&logoColor=white" alt="Jellyfin" height="24" />
  <img src="https://img.shields.io/badge/Emby-52B54B?style=for-the-badge&logo=emby&logoColor=white" alt="Emby" height="24" />
  <img src="https://img.shields.io/badge/Plex-282A2D?style=for-the-badge&logo=plex&logoColor=E5A00D" alt="Plex" height="24" />
  <img src="https://img.shields.io/badge/Silo-1718c9?style=for-the-badge&logo=data%3Aimage%2Fsvg%2Bxml%3Bbase64%2CPHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjAgMCAyNCAyNCIgZmlsbD0id2hpdGUiPjxwYXRoIGQ9Ik04LjUgMS41bDggMy42Yy43LjMuNyAxLjMgMCAxLjZsLTggMy42Yy0uNi4zLTEuMy0uMi0xLjMtLjhWMi4zYzAtLjcuNy0xLjEgMS4zLS44eiIvPjxwYXRoIGQ9Ik03LjIgMTIuMmw5LjYtNC4yYy42LS4zIDEuMi4yIDEuMi44djIuMmMwIC40LS4yLjgtLjYuOWwtOS42IDQuMmMtLjYuMy0xLjItLjItMS4yLS44di0yLjJjMC0uNC4yLS44LjYtLjl6bTAgNC41bDkuNi00LjJjLjYtLjMgMS4yLjIgMS4yLjh2Mi4yYzAgLjQtLjIuOC0uNi45bC05LjYgNC4yYy0uNi4zLTEuMi0uMi0xLjItLjh2LTIuMmMwLS40LjItLjguNi0uOXptMCA0LjVsOS42LTQuMmMuNi0uMyAxLjIuMiAxLjIuOHYyLjJjMCAuNC0uMi44LS42LjlsLTkuNiA0LjJjLS42LjMtMS4yLS4yLTEuMi0uOHYtMi4yYzAtLjQuMi0uOC42LS45eiIvPjwvc3ZnPg%3D%3D" alt="Silo" height="24" />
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

Reeleel scans your Jellyfin, Emby, Plex, or Silo library, downloads official trailers for newly added titles (or your whole library on demand), and saves them alongside your media. Built for Raspberry Pis, mini PCs, and NAS boxes.

## Why Reeleel

- **Lightweight:** Single Go binary with embedded SQLite and near-zero idle usage.
- **No transcoding:** Stream-copies 1080p trailers to `.mp4` on a schedule or via Jellyfin/Plex webhook.
- **Safe by default:** Baselines your existing library first, preserves local trailers, and never modifies your media.
- **Flexible & language-aware:** Downloads all remote trailers or only the top pick, preferring `TRAILER_LANGUAGES` ([reference](docs/REFERENCE.md#language-specific-trailers)).
- **Monitoring & dashboards:** Built-in `/healthz`, `/readyz`, Prometheus `/metrics`, push heartbeats (`HEALTHCHECK_PING_URL`), and read-only `/api/v1/status` (`STATUS_API_TOKEN`) for Homepage, Glance, Dashy, Uptime Kuma, and Grafana ([reference](docs/REFERENCE.md#monitoring--homepage-dashboards)).
- **Native layout:** Saves trailers inside `trailers/` beside your media and refreshes titles automatically.

## Quick start

### Option 1: Install with an LLM (recommended)

Paste this prompt into an AI coding agent (Claude Code, Codex, etc.) on your media server host:

```text
Install Reeleel from https://github.com/sajadabedi/reeleel for my media server and verify it's running.
```

### Option 2: One-line installer

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.10.0/scripts/install.sh | bash
```

### Option 3: Docker Compose

```yaml
services:
  reeleel:
    image: ghcr.io/sajadabedi/reeleel:v0.10.0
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

Then run `docker compose up -d`. For Emby, swap in `EMBY_URL` and `EMBY_API_KEY`; for Plex, swap in `PLEX_URL`, `PLEX_TOKEN`, and `TMDB_API_KEY`; for Silo, swap in `SILO_URL` and `SILO_API_KEY` (see [.env.example](.env.example) and [docker-compose.example.yml](docker-compose.example.yml)).

> [!TIP]
> For native Windows Jellyfin, Emby, Plex, or Silo, see [Windows path mapping](docs/REFERENCE.md#windows-path-mapping). For two containers, ensure the container path on the right side of your media volume (`/data`) matches what your media server sees inside its own container. Running on Unraid? Use the [Unraid notes](docs/REFERENCE.md#unraid) and [Docker template](unraid/reeleel.xml).

## Getting an API key

- **Jellyfin:** Open **Dashboard** → **API Keys**, click **+**, name it `Reeleel`, and paste the key into `JELLYFIN_API_KEY`.
- **Emby:** Create an [Emby API key](https://dev.emby.media/doc/restapi/API-Key-Authentication.html) from the server dashboard and set `EMBY_URL` and `EMBY_API_KEY`.
- **Plex:** [Find your Plex token](https://support.plex.tv/articles/204059436-finding-an-authentication-token-x-plex-token/) and set `PLEX_URL`, `PLEX_TOKEN`, and `TMDB_API_KEY` (Plex does not expose remote trailer URLs). Enable **Use local assets** in each Plex library's **Advanced** settings.
- **Silo:** Open **Admin** → **Sign-in & Security** → **API Keys**, create an **unscoped admin API key** (required for item files, metadata refresh, and viewer trailer/language enrichment; `admin:catalog:paths` alone is insufficient), and set `SILO_URL` and `SILO_API_KEY`.

## How it works

Reeleel baselines your library on its first scan, checks for new titles every 30 minutes (or on demand via Jellyfin/Plex webhook), downloads one 1080p trailer at a time with a 2-minute YouTube delay, validates streams with `ffprobe`, and atomically moves finished files into place before refreshing the title.

Set `AUTO_DOWNLOAD_MODE` to control automatic behavior (default: `new`):

| Mode | Behavior |
| --- | --- |
| `new` | Baseline existing library, then download trailers only for newly added titles *(default)* |
| `all` | Automatically backfill every title missing a trailer (newest additions first) |
| `off` | Keep inventory updated without queuing automatic downloads |

Run one-off scans or migrate legacy inline trailers anytime:

```bash
docker exec reeleel reeleel scan --all
docker exec reeleel reeleel scan --all --limit 10
docker exec reeleel reeleel scan --new
docker exec reeleel reeleel migrate --dry-run
docker exec reeleel reeleel migrate --apply
```

Trailers are saved inside a `trailers/` folder (default `Trailers/` for Plex) next to each item's media:

```text
Your Content Folder/
  ...your files
  trailers/
    Official Trailer [youtube-8g18jFHCLXk].mp4
    Teaser Trailer [vimeo-1084537].mp4
```

By default (`TRAILER_DOWNLOAD_MODE=all`), Reeleel saves every distinct remote trailer URL listed by your server with unique filenames; set `TRAILER_DOWNLOAD_MODE=best` for a single `Official Trailer.mp4` ([reference](docs/REFERENCE.md#multiple-remote-trailers-trailer_download_mode)), and `SEASON_TRAILERS=true` with `TMDB_API_KEY` for per-season TV trailers ([reference](docs/REFERENCE.md#per-season-trailers)). Existing inline `*-trailer` files (e.g., from Trailarr) are left untouched by default and can be moved into `trailers/` with `reeleel migrate` ([reference](docs/REFERENCE.md#migrating-existing-inline-trailers)).

> [!WARNING]
> If you supply YouTube cookies for tricky downloads, **never use your main personal Google account**—use a disposable account ([cookies & rate-limit guide](docs/REFERENCE.md#cookies--youtube-rate-limit-guidance)).

## Technical reference

Full configuration variables, candidate selection, HTTP API ([OpenAPI 3.1](api/openapi.yaml)), webhooks, Docker networking, backups, and troubleshooting live in **[docs/REFERENCE.md](docs/REFERENCE.md)**.

## License

[MIT License](LICENSE) © 2026 Sajjad Abedi
