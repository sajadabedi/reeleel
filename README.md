![Reeleel](docs/assets/cover.png)

# Reeleel

**Automatic local trailers for your Jellyfin library, with zero fuss.**

Reeleel watches your Jellyfin library, quietly downloads official trailers for newly added titles (or your whole library on demand), and tucks them right next to your files so Jellyfin picks them up naturally.

No separate media managers, no extra databases to babysit, and sensible defaults that work straight out of the box.

---

## Quick start

### Option 1: One-line installer (recommended)

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.2.0/scripts/install.sh | bash
```

It checks your system, asks a few simple questions (your Jellyfin address, API key, and where your media lives), and starts Reeleel in the background with safe defaults.

### Option 2: Docker Compose

Create a `docker-compose.yml` file with just your Jellyfin details and media folder:

```yaml
services:
  reeleel:
    image: ghcr.io/sajadabedi/reeleel:v0.2.0
    container_name: reeleel
    restart: unless-stopped
    user: "1000:1000"
    environment:
      JELLYFIN_URL: http://jellyfin:8096
      JELLYFIN_API_KEY: your-jellyfin-api-key
    volumes:
      - /path/to/your/media:/data:rw
      - ./config:/config
    ports:
      - "127.0.0.1:7890:7890"
```

Then run `docker compose up -d`. By default Reeleel inventories the existing library without backfilling it, then automatically downloads trailers only for titles added afterward. Quality stays at 1080p and downloads are politely paced.

> **Tip:** Make sure the container path on the right side of your media volume (`/data` above) matches the folder path Jellyfin sees inside its own container.

---

## Getting a Jellyfin API key

1. Open Jellyfin as an administrator.
2. Go to **Dashboard** → **API Keys**.
3. Click **+** to create a key, give it a name like `Reeleel`, and save.
4. Paste that key into `JELLYFIN_API_KEY` (or when the installer asks for it).

---

## What happens once it’s running

- **Builds a safe baseline:** The first scan records your current library without suddenly queueing hundreds of old titles.
- **Scans automatically:** Reeleel checks Jellyfin shortly after starting up, and again every 30 minutes.
- **Downloads new titles:** After the baseline, newly discovered Jellyfin movies and shows automatically get trailer jobs.
- **Skips what you already have:** If a trailer is already there, Reeleel skips it completely and leaves your own files alone.
- **Refreshes Jellyfin:** Once a new trailer lands, Reeleel nudges Jellyfin so the trailer button shows up right away.

### Backfill everything or download nothing

The default mode is `new`. You can select all three behaviors with `AUTO_DOWNLOAD_MODE`:

- `new` — baseline the current library, then download trailers only for newly discovered titles.
- `all` — automatically backfill every title missing a trailer.
- `off` — keep the inventory updated without automatically downloading anything.

You can also trigger one-off scans against the running container:

```bash
docker exec reeleel reeleel scan --all
docker exec reeleel reeleel scan --all --limit 10
docker exec reeleel reeleel scan --new
docker exec reeleel reeleel scan --inventory
```

---

## Where trailers are saved

Trailers are saved right next to the files in a `trailers/` folder, which Jellyfin picks up automatically:

```text
Your Content Folder/
  ...your files
  trailers/
    Official Trailer.mp4
```

---

## A small note about YouTube

Reeleel downloads one trailer at a time and pauses for a couple of minutes between YouTube downloads so large libraries fill in gently without getting temporarily blocked.

If you ever decide to give Reeleel YouTube cookies for trickier downloads, **please don't use cookies from your main personal Google account**. Use a throwaway account instead.

---

## Want the technical details?

Everything deeper—all environment variables, turning off automatic downloads, picking specific trailers manually, the HTTP API, connecting across Docker networks, backups, and troubleshooting—lives in **[docs/REFERENCE.md](docs/REFERENCE.md)**.

[MIT License](LICENSE) © 2026 Sajjad Abedi
