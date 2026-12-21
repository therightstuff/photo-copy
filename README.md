## Photo Copy

Copy and backup your photos and videos.<br>
Copy between Google Photos, Flickr, AWS S3, and local directories.<br>
<a href="https://github.com/bdeitte/photo-copy/actions/workflows/ci.yml"><img src="https://github.com/bdeitte/photo-copy/actions/workflows/ci.yml/badge.svg" alt="CI"></a>

photo-copy transfers photos and videos between Google Photos, Flickr, AWS S3, and local directories. It handles the download, upload, and metadata. Use it to:
- **Back up** your photo library to a local drive or AWS S3
- **Move photos** between services (Flickr to Google Photos, Flickr to S3, etc.)
- **Consolidate** scattered photos from multiple services into one place

photo-copy transfers files and embedded metadata (dates, titles, descriptions, tags). It does not currently transfer albums, collections, comments, or favorites — just the photos and videos themselves.

## Quick Start

:warning: Google Photos, Flickr, and S3 support are fairly well-tested and have been used by me, but they don't support albums. iCloud support is in here too, but it hasn't been tested.

Requires Go 1.25+. Build the binary first:
```bash
# Or setup.bat on Windows
./setup.sh
```

### Development container

Open this repository in VS Code and run **Dev Containers: Reopen in Container**.
The container includes Go 1.25, golangci-lint, and a system-installed rclone.
It runs as a non-root user, mounts this checkout, and uses dedicated Go caches.
Named volumes preserve installed VS Code extensions and server state across
rebuilds. The default configuration leaves Git authentication to your editor
and keeps host AI agent directories, photo libraries and the Docker socket
outside the container.

For personal settings, we recommend running the configuration generator on
the host before reopening the folder. For example, to install Git Graph and
the Codex extension, run

```bash
python3 scripts/configure-devcontainer.py --git-graph --codex-extension
```

See [local configuration](CONTRIBUTING.md#local-configuration) for optional
read/write mounts, Git prompt settings and how to return to the defaults.
VS Code can forward your host SSH agent. See [SSH setup](CONTRIBUTING.md#host-git-over-ssh).
No setup or tests run automatically when the container starts.

Inside the container:

```bash
./setup.sh
scripts/verify.sh
```

From the host, run the same checks in a disposable container:

```bash
scripts/verify-container.sh
```

For Google Photos → S3, follow [the migration guide](MIGRATION.md). It includes
preserving the original Takeout archives, a trial upload, and content verification.

### Manage a migration in a local web app

Build the host executable **inside the devcontainer**, then run it directly on
macOS, Linux, or Windows. The embedded web UI imports Takeout ZIPs, remembers your
titles, descriptions, tags and categories, lets you migrate selected batches to S3 + DynamoDB, and
browses a reconciled cloud catalog. AWS credentials stay on the host.
Select all matching items across pages, then uncheck any exclusions. You can
pause or stop migration after the current item finishes. Pausing saves the
remaining queue across restarts. Stopping discards it.
Import checks and corrects capture dates automatically and saves duplicate hashes in the local workspace. Select 2 to 640 cards and choose **Mark as duplicates** to link them locally. Choose **Status → Duplicates only** to review manual links and content matches outside Trash. Both pagination bars offer **Auto**, **20**, **50** or **100** items per page. Older libraries calculate missing hashes on first use. When the workspace contains data, choose **Clean import** to replace the entire local library, **Combine imports** to decide whether to replace or rename duplicates, or **Cancel**. Review files without reliable capture dates under **Import warnings**.

Bare app launches offer web setup or terminal prompts and remember your choices.
Use `serve --web` to choose the workspace in the browser, or `serve --configure`
for prompts. Bare builds guide the host target; use `--configure` to change it.
Startup and the web UI can create a private S3 bucket using the default AWS
profile, or explain/check the required properties of a bucket you provide.
Web Storage setup can also create an on-demand DynamoDB table, and lists AWS
regions by ID and name. Use **Restart app** in the browser to relaunch the app
and reconnect on the same port. After verifying all migration batches, choose
[**Workspace cleanup**](LOCAL_LIBRARY.md#disconnect-and-remove-a-workspace-after-migration)
in **Bring in your media** to disconnect before removing the local folder.
The next launch opens web setup.

In **Storage setup → Migration format**, new destinations default to **v2**,
designed specifically for [s3-photo-gallery](https://github.com/industrial-curiosity/s3-photo-gallery).
Choose **v1** for legacy tables. Existing workspaces retain their format.
V2 migrations generate WebP previews. For existing entries, use **Backfill
gallery previews**. Photo Copy offers to install FFmpeg for video posters
when it finds a supported package manager. Use a separate v2 table for
testing until both applications have been verified together against AWS.

See [the local library guide](LOCAL_LIBRARY.md) for builds, setup, cloud schema,
verification costs, and recovery.

### Back up your photos

Download your library to a local directory or S3 for safekeeping.

```bash
# Initial configuration of flickr
./photo-copy config flickr
# Download all Flickr photos to a local directory
./photo-copy flickr download ~/flickr-backup

# Initial configuration of S3
./photo-copy config s3
# Back up local photos to S3 Glacier Deep Archive
./photo-copy s3 upload ~/photos my-bucket/photos/
```

When you run a config command, all credentials are saved to `~/.config/photo-copy/` (override with `PHOTO_COPY_CONFIG_DIR`).

### Move photos between services

Download from one service, then upload to another. photo-copy uses a local directory as the intermediate step — there is no direct service-to-service transfer. Configure the destination service first; Takeout import needs no Google API credentials.

```bash
./photo-copy config flickr
./photo-copy config google

# Flickr → Google Photos
./photo-copy flickr download ~/flickr-photos
./photo-copy google upload ~/flickr-photos

./photo-copy config s3

# Google Takeout → S3
./photo-copy google download ~/takeout-zips ~/google-photos
./photo-copy s3 upload ~/google-photos my-bucket/photos/
```

### Dates and duplicates

Dates on old photos are not always accurate across services. photo-copy reads EXIF data, MP4 container metadata, and service API dates to set the best available timestamp, but some photos — especially older ones — may still have wrong dates.

Duplicates can happen when downloading from one service and uploading to another, even with identical files. Each photo service handles deduplication differently, and their behavior changes over time. Use `--date-range` to transfer in smaller batches and reduce the chance of duplicates building up across repeated runs.

## Flickr

Configure credentials:

```bash
./photo-copy config flickr    # Flickr API key + OAuth
```

Download and upload:

```bash
# Download all photos
./photo-copy flickr download ~/flickr-photos

# Download only photos taken in 2023
./photo-copy flickr download --date-range 2023-01-01:2023-12-31 ~/flickr-photos

# Download the first 100 photos
./photo-copy flickr download --limit 100 ~/flickr-photos

# Upload local photos
./photo-copy flickr upload ~/photos

# Upload only photos from 2020 onward, limit to 500
./photo-copy flickr upload --date-range 2020-01-01: --limit 500 ~/photos
```

## Google Photos

The Google Photos API only allows access to photos the app itself uploaded. Downloading your full library requires Google Takeout — a manual zip export from Google.

Configure credentials (needed for upload only, not Takeout download):

```bash
./photo-copy config google
```

Upload:

```bash
# Upload local photos
./photo-copy google upload ~/photos

# Upload only photos taken before 2024, limit to 1000
./photo-copy google upload --date-range :2023-12-31 --limit 1000 ~/photos
```

Download via Google Takeout:

```bash
# Export your library via Google Takeout, then point at the zip directory
./photo-copy google download ~/takeout-zips ~/google-photos
```

**Google Takeout details:**
- **Album preservation** — Files in album folders are extracted into subdirectories (e.g., `Trip to Paris/photo.jpg`). Files in year folders (`Photos from 2022`) go to the output root.
- **Deduplication** — Photos in both an album folder and a year folder are extracted once (album copy kept). Photos in multiple albums are kept in all.
- **Metadata embedding** — Title, description, and creation date from JSON sidecar files are embedded as XMP metadata into JPEG and MP4/MOV files. File system timestamps are set from the photo's taken date.
- **`--no-metadata`** — Leave extracted files unmodified: skip XMP embedding, container timestamp updates, and filesystem timestamp restoration.

## S3

Uploads default to Glacier Deep Archive — inexpensive long-term storage, but restoring files takes hours. Use `--storage-class` to change (e.g., `STANDARD`, `GLACIER`).

S3 uses a trusted `rclone` installed on PATH (included in the devcontainer).
To select another verified executable, set `PHOTO_COPY_RCLONE_PATH` to its absolute
path. Binaries in the checkout or current directory are not selected automatically.

Configure credentials:

```bash
./photo-copy config s3
```

Upload and download:

```bash
# Upload to S3
./photo-copy s3 upload ~/photos my-bucket/photos/

# Upload using full URL
./photo-copy s3 upload ~/photos https://my-bucket.s3.us-west-2.amazonaws.com/photos/

# Upload with standard storage class
./photo-copy s3 upload ~/photos my-bucket/photos/ --storage-class STANDARD

# Upload only files modified in 2023, limit to 200
./photo-copy s3 upload --date-range 2023-01-01:2023-12-31 --limit 200 ~/photos my-bucket/photos/

# Download from S3
./photo-copy s3 download my-bucket/photos/ ~/photos

# Download using full S3 URL
./photo-copy s3 download https://my-bucket.s3.us-west-2.amazonaws.com/photos/ ~/photos

# Download only files modified since 2024
./photo-copy s3 download --date-range 2024-01-01: my-bucket/photos/ ~/photos
```

**Glacier/Deep Archive downloads:** Files in Glacier or Deep Archive require two steps. The first run initiates a Bulk restore (5-12 hours). Re-run the same command after restore completes to download. Files already restored or in Standard storage download immediately. Already-downloaded files are skipped.

```bash
# First run initiates restore
./photo-copy s3 download my-bucket/photos/ ~/photos

# Re-run after a few hours to download restored files
./photo-copy s3 download my-bucket/photos/ ~/photos
```

## iCloud Photos

Download works on all platforms. Upload requires macOS with Photos.app and iCloud Photos sync enabled. Note that iCloud support is untested against a real account, so be careful here!

Configure credentials (needed for download only):

```bash
./photo-copy config icloud
```

Download and upload:

```bash
# Download all photos
./photo-copy icloud download ~/icloud-photos

# Download the 50 most recently uploaded photos
./photo-copy icloud download --limit 50 ~/icloud-photos

# Upload local photos (macOS only — imports into Photos.app)
./photo-copy icloud upload ~/photos

# Upload only photos from 2022-2023
./photo-copy icloud upload --date-range 2022-01-01:2023-12-31 ~/photos
```

**iCloud download notes:**
- Requires Apple ID with 2FA. Run `photo-copy config icloud` to authenticate.
- Session cookies expire approximately every 2 months — re-run config to re-authenticate.
- Advanced Data Protection must be disabled.
- Install a trusted icloudpd on PATH, or set `PHOTO_COPY_ICLOUDPD_PATH` to an absolute verified executable path. Repository binaries are not selected automatically.

**iCloud upload notes:**
- No config needed — imports directly into Photos.app via osxphotos. If iCloud Photos sync is enabled, files upload to iCloud automatically.
- `--no-metadata` has no effect on iCloud commands.
- Install a trusted osxphotos on PATH, or set `PHOTO_COPY_OSXPHOTOS_PATH` to an absolute verified executable path.

## Features

### Service capabilities

| Service | Download | Upload | Config required | Platform limits |
|---------|----------|--------|-----------------|-----------------|
| Flickr | Yes | Yes | Yes | — |
| Google Photos | Yes, through Takeout import | Yes | Upload only | 10,000 uploads/day |
| S3 | Yes | Yes | Yes | — |
| iCloud | Yes | macOS only | Download only | Upload requires Photos.app |


### Resumable transfers

All transfers are resumable — re-running the same command picks up where it left off:

- **Flickr downloads** — A `transfer.log` in the output directory tracks downloaded files. Already-downloaded files are skipped.
- **Google Photos uploads** — An upload log tracks completed uploads. Files in subdirectories are tracked by relative path.
- **S3** — Handled by rclone, which compares source and destination and only transfers changed or missing files.
- **iCloud downloads** — Handled by icloudpd, which skips files already in the output directory by filename.
- **iCloud uploads** — Each run imports all files; Photos.app deduplicates automatically.

Failed files are not marked as completed, so re-running retries them automatically.

**Duplicates in resumable transfers:** Resumable transfers skip files completed in the current run. Flickr and Google Photos uploads do not check whether a file already exists in the service — re-uploading the same files creates duplicates. S3 avoids this via rclone's file comparison. iCloud uploads rely on Photos.app deduplication. The Google Takeout CLI renames on filename collision (e.g., `photo_1.jpg`).

### Rate limiting and retry

- **Flickr** — Requests throttled to stay under 3,600/hour. The interval adapts: doubles on HTTP 429, gradually decreases on success. 429 responses retry indefinitely with exponential backoff capped at 5 minutes. 5xx errors retry up to 7 times. Both honor `Retry-After` headers.
- **Flickr uploads** — Continue past individual failures. 10 consecutive failures abort the transfer.
- **Google Photos** — 10,000 uploads/day limit. Transfers are capped at 10,000 with a log message — re-run the next day.

### Filtering options

- `--date-range YYYY-MM-DD:YYYY-MM-DD` — Only process files in the date range. Either side can be omitted (e.g., `2020-01-01:` for 2020 onward).
- `--limit N` — Only process the first N files. For iCloud downloads, this maps to icloudpd's `--recent` flag (N most recently uploaded).

**Date sources by command:**
- **Flickr download**: `date_taken` (preferred) or `date_upload` from the API.
- **Flickr/Google/iCloud upload**: EXIF DateTimeOriginal (JPEG) or MP4 creation time, falling back to file modification time.
- **S3**: rclone `--min-age`/`--max-age` — filters by file modification time, not embedded metadata.
- **iCloud download**: icloudpd's date filtering (photo creation date from iCloud). `--limit` selects the N most recently uploaded.

### Media metadata preservation

Flickr and Google Takeout downloads preserve original dates and embed metadata.

**Flickr downloads:**
- Video files get dates written into MP4/QuickTime container metadata plus file system modification time. Photo files get file system modification time set. Uses `date_taken` when available, falls back to `date_upload`.
- Title, description, and tags embedded as XMP (Dublin Core) into JPEG and MP4/MOV files. HTML in descriptions is stripped to plain text.

**Google Takeout downloads:**
- Photo file times prefer Google's `photoTakenTime` over JPEG EXIF `DateTimeOriginal` and camera filenames, except for likely upload times. The web app applies these dates during import. Choose **Status → Google Photos dates** to review them. MP4/MOV files use the sidecar date, falling back to the movie header and filename. Google creation time and ZIP entry time are last resorts. The web importer also compares JPEG copies to recover capture dates when Google appears to have recorded an upload time.
- Title and description from JSON sidecars embedded as XMP into JPEG and MP4/MOV files.

`--no-metadata` leaves downloaded files unmodified during Flickr and Google Takeout downloads — skips XMP embedding, container timestamp updates, and filesystem timestamp restoration.

### Subdirectory support

All upload commands recursively scan subdirectories. S3 preserves the subdirectory structure in the upload path. Google Takeout downloads preserve album folder structure as subdirectories.

### Transfer summary and validation

Every transfer prints a summary and writes a report file: file counts (succeeded, skipped, failed), total size, elapsed time, and any errors.

Validation checks after transfer:
- **Count verification** — Expected vs actual file counts.
- **Zero-size detection** — Scans for empty files after downloads.
- **Log consistency** (Flickr) — Verifies transfer.log entries have corresponding files on disk.

Report files are written to the transfer directory as `photo-copy-report-{service}-{operation}-{timestamp}.txt`.

### Debug mode

Add `--debug` to any command for verbose logging:

```bash
./photo-copy flickr download ~/photos --debug
```

## Organizing your photos

photo-copy handles transfers. For browsing, organizing, and verifying dates on your local files, try out these tools:

- **[PhotoPrism](https://www.photoprism.app/)** — Self-hosted photo management
- **[Immich](https://immich.app/)** — Self-hosted photo management
- **[digiKam](https://www.digikam.org/)** — Desktop photo management
- **[Darktable](https://www.darktable.org/)** — Photo workflow and raw processing

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md) for development setup, linting, testing, and integration test instructions.

## Acknowledgments

photo-copy relies on these open-source tools for parts of upload and download:

- **[rclone](https://rclone.org/)** — S3 uploads and downloads
- **[icloudpd](https://github.com/icloud-photos-downloader/icloud_photos_downloader)** — iCloud Photos downloads
- **[osxphotos](https://github.com/RhetTbull/osxphotos)** — iCloud Photos uploads on macOS

