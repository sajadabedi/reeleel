# Reeleel

**Automatic local trailers for your Jellyfin library, with zero fuss.**

Reeleel watches your Jellyfin content, quietly downloads official trailers for anything missing one, and tucks them right next to your files so Jellyfin picks them up naturally.

No separate media managers, no extra databases to babysit, and sensible defaults that work straight out of the box.

---

## Quick start

### Option 1: One-line installer (recommended)

```bash
curl -fsSL https://raw.githubusercontent.com/sajadabedi/reeleel/v0.1.1/scripts/install.sh | bash
```

It checks your system, asks a few simple questions (your Jellyfin address, API key, and where your media lives), and starts Reeleel in the background with safe defaults.

### Option 2: Docker Compose

Create a `docker-compose.yml` file with just your Jellyfin details and media folder:

```yaml
services:
  reeleel:
    image: ghcr.io/sajadabedi/reeleel:v0.1.1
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

Then run `docker compose up -d`. Everything else—automatic scans, 1080p quality, polite download pacing—uses sensible defaults.

> **Tip:** Make sure the container path on the right side of your media volume (`/data` above) matches the folder path Jellyfin sees inside its own container.

---

## Getting a Jellyfin API key

1. Open Jellyfin as an administrator.
2. Go to **Dashboard** → **API Keys**.
3. Click **+** to create a key, give it a name like `Reeleel`, and save.
4. Paste that key into `JELLYFIN_API_KEY` (or when the installer asks for it).

---

## What happens once it’s running

- **Scans automatically:** Reeleel checks Jellyfin shortly after starting up, and again every 30 minutes.
- **Newest items first:** Recently added Jellyfin content is always checked and downloaded ahead of older items.
- **Downloads missing trailers:** When an item in your Jellyfin content doesn't have a trailer yet, Reeleel picks the best official trailer available (up to 1080p) and saves it next to the files.
- **Skips what you already have:** If a trailer is already there, Reeleel skips it completely and leaves your own files alone.
- **Refreshes Jellyfin:** Once a new trailer lands, Reeleel nudges Jellyfin so the trailer button shows up right away.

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
