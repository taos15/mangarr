# mangarr

The missing *arr/organizer tier for a self-hosted manga stack.

Manga downloaders (Suwayomi, Tranga) write output organized **by source**. Readers (Kavita, Komga) want it organized **by content type** — manga / manhwa / manhua — with type-appropriate reading direction. Nothing bridges the two. mangarr does. It watches the download folder, classifies each series by country of origin (via AniList), files it into the correct type library (hardlink / move / copy, with optional renaming), and triggers a Kavita or Komga scan. Like Sonarr, but for manga, and organizer-only — it doesn't download.

```
Suwayomi / Tranga  →  /media/Downloads/  →  [ mangarr ]  →  /media/Library/Books/<type>/  →  Kavita / Komga
   (download)                              classify + file                                    (read)
```

## Status

MVP implemented: scanner, AniList classifier (with SQLite-backed cache), filer (hardlink/move/copy + rename scheme), independent Kavita and Komga scan triggers, scheduled poller, embedded HTMX UI (Series / Unmatched / Activity / Settings), JSON API. Single static Go binary, Alpine-based Docker image, CI to GHCR.

## Quick start

All environment variables are optional:
- `MANGARR_DOWNLOAD_ROOTS` — comma-separated paths to watch, copied into Settings at startup only when no download roots are saved there. Otherwise manage them in Settings.
- `MANGARR_DB_PATH` — SQLite path (default `/config/mangarr.db`)
- `MANGARR_BROWSE_ROOTS` — comma-separated absolute directories inside the container for the Settings filesystem pickers (for example, `MANGARR_BROWSE_ROOTS=/mnt/comics,/mnt/incoming`). Unset or blank keeps `/media,/config`; an explicit list replaces both. Mount the desired directories in the container. This does not change the download roots.
- `MANGARR_HTTP_ADDR` — listen address (default `:8590`)
- `MANGARR_ANILIST_ENDPOINT` — override AniList GraphQL URL

```bash
docker run --rm -p 8590:8590 \
  -e MANGARR_DOWNLOAD_ROOTS=/media/Downloads \
  -v /path/to/config:/config \
  -v /path/to/media:/media \
  ghcr.io/taos15/mangarr:latest
```

`latest` follows `main` and `nightly` follows `dev`. The container runs as `568:568`; to use another owner add for example `--user 99:100`. That user needs write access to `/config`, the download folders and the library folders. Hardlinks need downloads and library under the same mount.

Then open `http://localhost:8590/settings`, add a library binding for each destination folder, optionally enter the URL, API key and library IDs for Kavita, Komga or both, and click **Save settings**. Restart after changing a reader URL or key. Two rename schemes are applied per file: the chapter scheme (`{series}`, `{chapter}`) and the volume scheme (`{series}`, `{volume}`, used for files named like `Vol. 001` with no chapter marker); both must file into the same series folder. Files whose destination is already owned by a different file are reported as **conflicts** (Activity page + series status) rather than skipped or overwritten. The first scan runs on startup; subsequent scans run on the configured poll interval (default 15 min). Hit **Rescan now** from the Series or Activity page to trigger a scan on demand.

## Upgrade and restore

The database is upgraded automatically at startup and must not be used with an older version afterwards. Before upgrading, click **Backup now** in Settings and download the file. It contains your saved credentials.

To restore: stop mangarr, replace `/config/mangarr.db` with the backup, delete `/config/mangarr.db-journal` if it exists, make sure the container user can write to the file, and start mangarr. This restores settings, bindings, choices and import history, not chapters. Chapters filed after the backup stay in the library but are no longer recognized as mangarr's own, so mangarr will not delete them.

## Why "organizer only"

Suwayomi handles browsing + downloading, Tranga handles monitoring ongoing series, Komf handles metadata enrichment. mangarr fills the one gap none of them cover: classifying downloaded series by type and filing them where the reader expects, so reading direction and library organization are correct automatically.

## Design

See [`docs/DESIGN.md`](docs/DESIGN.md) for the design rationale, and [`docs/plans/`](docs/plans/) for the implementation plan.
