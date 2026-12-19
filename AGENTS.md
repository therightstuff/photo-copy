# AGENTS.md

## Always build before reporting work complete

After every piece of work, run `scripts/build-host.sh` inside the devcontainer
from the final checkout. Rebuild the requested or saved host target and every
existing host target in `dist/`. Use explicit OS and architecture arguments
with a temporary `PHOTO_COPY_CONFIG_DIR` for additional targets to preserve
the user's saved choice.

Verify each resulting executable in `dist/` and report its path. For web UI
changes, verify that the executable embeds the updated assets and remind the
user to restart any running app after active work finishes. The temporary
binary built by `scripts/verify.sh` does not satisfy this requirement. If a
host build or verification fails, resolve it or report the blocker before
claiming completion.

## Keep changes and commits within the requested project scope

For reviews, analysis, and lessons for personal skills, return the results in
chat by default. Only write those results into this repository when the user
explicitly requests that destination. A review alone requires no commit.

After each loop of requested project changes, commit only the changes you
made for that task so roborev can review them. Preserve unrelated working
tree and staged changes, including changes left by a soft reset. If the user
asks to leave work uncommitted, respect that request.

## Troubleshoot and hand over across environments

Use the [troubleshooting guide](TROUBLESHOOTING.md) to diagnose failed jobs and
decide which checks belong on the host or in the devcontainer. If the task
requires access this session lacks, finish the independent checks, then use the
[handover protocol](TROUBLESHOOTING.md#hand-over-between-the-host-and-the-devcontainer).
Give the user the local handover path and the environment for the receiving agent.

## Build & Run

Go version: 1.25 (see `go.mod`).

```bash
go build -o photo-copy ./cmd/photo-copy     # build binary
go test ./...                                 # run all tests
go test ./internal/flickr/                    # run tests for a single package
go test ./internal/flickr/ -run TestBuildAPI  # run a single test
```

Setup: `./setup.sh` (builds binary and verifies tool binaries exist in `tools-bin/`).

## Linting & Testing

```bash
golangci-lint run ./...                       # run all linters
go test ./...                                 # run all tests
go test ./internal/cli/ -tags integration    # run integration tests
```

Always run `golangci-lint run ./...` and `go test ./...` after making code changes, before committing. Fix any lint errors or test failures before proceeding.

Automatic AI agent execution hooks are disabled. Run `scripts/verify-container.sh` from the host or `scripts/verify.sh` inside the devcontainer before committing. Never enable repository hooks automatically when inspecting an untrusted clone.

## Go Coding Standards

Follow [Effective Go](https://go.dev/doc/effective_go) conventions:

- **Formatting:** `gofmt` is the standard. The `golangci-lint` config (`.golangci.yml`) enables: govet, staticcheck, errcheck, unused, ineffassign, gocritic.
- **Naming:** MixedCaps/mixedCaps only, no underscores. No `Get` prefix on getters. One-method interfaces use `-er` suffix.
- **Errors:** Always check errors immediately. Return `(value, error)` pairs. Never silently ignore errors.
- **Comments:** Doc comments on all exported identifiers. No intervening blank line between comment and declaration.
- **Control flow:** Eliminate error cases early (guard clauses), keep the success path unindented. Omit `else` when the `if` body ends in `return`.
- **Concurrency:** Share memory by communicating (channels), not by communicating via shared memory.
- **Zero values:** Design types so zero values are useful without further initialization.

## Architecture

Go CLI app using [cobra](https://github.com/spf13/cobra) for command structure. Entry point: `cmd/photo-copy/main.go` calls `cli.Execute()`.

### Package layout (`internal/`)

- **catalog/** - Host-run local web app (`photo-copy serve`) with an embedded UI, bbolt workspace, remembered manual labels, content-addressed S3 uploads, verified per-item checkpoints, and a versioned DynamoDB catalog. Named Takeout sources are configured and switched live in the web UI, with per-source extraction directories and resume logs, source filtering, and content-hash deduplication across accounts. The web Import action stages extraction and date recovery together. Nonempty workspaces offer Clean import across all sources, Combine imports with Replace or Rename prompts, and Cancel. Source settings stay in the local workspace. Storage setup in the terminal and web UI can create a protected S3 bucket using the default AWS profile, or inspect an existing bucket without modifying it. AWS SDK v2 uses host credentials independently of legacy S3/rclone configuration. Build host binaries inside the devcontainer with `scripts/build-host.sh`; bare app invocations first offer web setup (workspace selection before opening a catalog) or terminal prompts; `serve --web` and `serve --configure` choose a route directly. Workspace selection requires an empty/new folder or a previous workspace containing catalog.db and media/, with original ZIPs kept elsewhere. Build invocations guide missing target settings and remember choices; see `LOCAL_LIBRARY.md`.
- **cli/** - Cobra command definitions. `root.go` wires subcommands (`flickr`, `google`, `s3`, `icloud`, `config`) and uses `signal.NotifyContext` + `ExecuteContext` for cancellation. Each subcommand file defines its own flags and invokes the corresponding service client. `config_interactive.go` handles interactive credential prompts. Integration tests are split per service (`flickr_integration_test.go`, `google_integration_test.go`, `integration_test.go`).
- **config/** - JSON-based credential storage in `~/.config/photo-copy/`. Separate files per service (`flickr.json`, `google_credentials.json`, `google_token.json`, `s3.json`).
- **flickr/** - Flickr API client with OAuth 1.0a signing (`oauth.go`), HTTP helpers with retry/throttle (`http.go`), download logic (`download.go`), upload logic (`upload.go`, uses `filepath.WalkDir` for recursive subdirectory discovery), date resolution (`dates.go`), and metadata building (`metadata.go`). Uses transfer log files (`transfer.log`) for resumable downloads.
- **google/** - Google Photos API client with OAuth2 flow. `takeout.go` orchestrates a two-phase scan/extract approach for Google Takeout zip archives with context-aware cancellation. `takeout_scan.go` handles zip scanning, folder classification (album vs year folder), JSON sidecar matching (across zip parts), and deduplication decisions. `takeout_meta.go` handles JSON sidecar parsing (`photoTakenTime`, title, description). Metadata is embedded using the `jpegmeta`, `mp4meta`, and `xmp` packages. Uses upload log files (tracking by relative path) for resumable uploads.
- **s3/** - S3 operations via a trusted rclone subprocess. `rclone.go` resolves an absolute `PHOTO_COPY_RCLONE_PATH` override or rclone on PATH, and generates temporary credential configuration. `s3.go` builds rclone command args and runs them. `glacier.go` handles Glacier/Deep Archive detection and restore initiation. Upload defaults to Glacier Deep Archive (`--s3-storage-class DEEP_ARCHIVE`), configurable via `--storage-class` flag. Download detects Glacier objects, initiates Bulk restore (7-day availability), and reports pending restores — users re-run to download after restore completes.
- **icloud/** — iCloud Photos client. Downloads via icloudpd subprocess (cross-platform). Uploads via osxphotos subprocess (macOS only, imports into Photos.app which syncs to iCloud). No direct Apple API — both operations use trusted tools on PATH or explicit absolute executable overrides. Repository binaries are not selected automatically.
- **xmp/** - Shared XMP metadata types and Dublin Core packet builder. `Metadata` struct (Title, Description, Tags) with `IsEmpty()` check and `BuildDublinCorePacket()` for generating xpacket-wrapped XML. Used by both `jpegmeta` and `mp4meta`.
- **jpegmeta/** - Writes XMP metadata into JPEG files as APP1 segments via the shared `xmp` package. Also reads EXIF DateTimeOriginal via `rwcarlsen/goexif` for date-range filtering of uploads.
- **mp4meta/** - Sets creation/modification timestamps in MP4/MOV container metadata (`mvhd`/`tkhd`/`mdhd` boxes) using `abema/go-mp4`, and writes XMP metadata as UUID boxes via the shared `xmp` package. Also reads creation time from the `mvhd` box for date-range filtering of uploads.
- **daterange/** - Parses `--date-range YYYY-MM-DD:YYYY-MM-DD` flag values into a `DateRange` struct with optional `After`/`Before` bounds. `Contains()` checks if a time falls within the range.
- **mediadate/** - Resolves the best available date from a media file: EXIF `DateTimeOriginal` for JPEGs (via `rwcarlsen/goexif`), `mvhd` creation time for MP4/MOV (via `abema/go-mp4`), falling back to file modification time.
- **media/** - Shared `IsSupportedFile()` filter for supported photo/video extensions.
- **transfer/** - Shared `Result` struct for tracking transfer statistics (succeeded/failed/skipped counts, bytes, errors). `Validate()` checks for count mismatches and zero-size files (suppressed when `Limited` is true). `PrintSummary()` and `WriteReport()` use `ScanLabel` to customize output labels. `HandleResult()` is the standard CLI handler that runs validation, summary, and report. `Estimator` provides time-remaining estimates.
- **logging/** - Simple leveled logger (Debug/Info/Error) writing to stderr with timestamps.
- **testutil/mockserver/** - Configurable mock HTTP servers for Flickr and Google Photos, used by integration tests. Builder API with `OnGetPhotos()`, `OnGetSizes()`, etc. Shared handler factories (`RespondJSON`, `RespondSequence`).

### Key patterns

- All service clients follow the same pattern: `NewClient(config, logger)` returning a `*Client` with `Upload`/`Download` methods taking `context.Context`. Google's `NewClient` additionally takes `ctx` and `configDir` parameters and returns `(*Client, error)` because it performs OAuth2 token exchange during construction.
- Resumable transfers: Flickr uses an append-only `transfer.log` for resumable downloads; Google Photos uses `.photo-copy-upload.log` for resumable uploads (tracked by relative path for subdirectory support). Failed files are not logged, so re-running retries them automatically. S3 relies on rclone's built-in diffing.
- Transfer results: All Download/Upload methods return `*transfer.Result`. The CLI calls `transfer.HandleResult(result, log, dir)` which runs validation, prints a summary, and writes a report file. S3 uses `ScanDir()` after rclone completes since it can't track per-file results. When `--limit` stops a transfer early, `result.Limited` suppresses the expected-vs-actual count warning.
- Flickr rate limiting: Requests are throttled to 1/second (3,600/hour API limit) with adaptive throttle that increases on 429 responses and gradually decreases on success. HTTP 429 and 5xx responses trigger exponential backoff retry (up to 8 attempts), honoring `Retry-After` headers. Implemented in `retryableGet()` and `throttle()`/`onRateLimited()`/`onRequestSuccess()` in `flickr.go`.
- Uploads continue past failures: Both Flickr and Google uploads continue on per-file errors (logging them) rather than failing fast, with an abort threshold of 10 consecutive failures for Flickr.
- S3 delegates to a trusted rclone subprocess on PATH or `PHOTO_COPY_RCLONE_PATH`. Optional Git LFS binaries are not selected automatically; updaters require independently trusted checksums and never execute the old binary.
- The `--debug` flag on the root command enables verbose logging across all subcommands. CLI flags (`debug`, `limit`) are owned by a `rootOpts` struct (not package-level vars) for test isolation.
- The `--no-metadata` flag on `flickr download` and `google download` skips all metadata operations (XMP, MP4 creation time, filesystem timestamps).
- The `--date-range` flag filters by date: Flickr download uses API dates, uploads use `mediadate.ResolveDate()`, S3 uses rclone `--min-age`/`--max-age` (file mod time, not metadata).
- S3 commands accept a positional destination argument: plain bucket name (`my-bucket/prefix/`) or full S3 URL (`https://bucket.s3.region.amazonaws.com/prefix/`). URL format overrides the configured region. Parsing is in `cli/s3_destination.go`.
- Root-level flags `--no-metadata` and `--date-range` live in `rootOpts` with no-op warnings via `PersistentPreRunE` when used with inapplicable commands.
- Integration tests use env var overrides (`PHOTO_COPY_CONFIG_DIR`, `PHOTO_COPY_FLICKR_API_URL`, `PHOTO_COPY_GOOGLE_API_URL`, `PHOTO_COPY_TEST_MODE`, etc.) to redirect service URLs to mock servers and disable throttling.
- Flickr downloads preserve original dates: `date_taken` (preferred) or `date_upload` (fallback) from the API. Video files (`.mp4`, `.mov`) get MP4 container metadata updated via the `mp4meta` package; all files get file system timestamps set via `os.Chtimes`.
- Flickr downloads embed XMP metadata: title, description (HTML-stripped), and tags from the Flickr API are written as XMP (Dublin Core) into JPEG files (via `jpegmeta`) and MP4/MOV files (via `mp4meta`). Both use the shared `xmp` package for packet generation. HTML in descriptions is stripped using `golang.org/x/net/html` tokenizer. Metadata building is in `flickr/metadata.go`.
- HTTP timeouts use transport-level settings (DialContext, TLS, ResponseHeader) via `defaultTimeoutTransport()` cloned from `http.DefaultTransport` to preserve proxy/HTTP2/keepalive. No client-wide `Timeout` since large media transfers need unlimited body read time.
- OAuth token refresh is timeout-protected by injecting a timeout-configured `http.Client` via the `oauth2.HTTPClient` context key.
- Flickr OAuth nonce generation and signing return errors instead of panicking.
- Cobra command `Annotations` map declares feature support (e.g., `"supportsMetadata": "true"`) for declarative flag warnings.
- Google Takeout import uses a two-phase scan/extract approach: the scan phase builds an in-memory index with folder classification (album vs year folder), JSON sidecar matching (across zip parts), and dedup decisions; the extract phase writes files and embeds metadata. Both phases are context-aware: the scan phase checks `ctx.Err()` between zips, and the extract phase checks it per file. `extractFile` uses `copyWithContext` for cancellable large file copies. Archive names are validated, and extraction, metadata updates, and import-log access use a pinned `os.Root`. New media files are created exclusively; metadata temporary files use `internal/rootfile`.
- All upload commands (Flickr, Google Photos, iCloud) use `filepath.WalkDir` for recursive local subdirectory discovery. S3 uploads recurse via rclone.
- No album management — raw media files with embedded metadata only.

### Design constraints

- **Google Photos download:** The API only allows access to photos the app itself uploaded (since March 2025). Full library export requires Google Takeout (manual zip export), hence the `google download` command requires Google Takeout zip files.
- **Google Photos upload limit:** 10,000 uploads/day, enforced in code.
- **Cross-service copies** (e.g., Flickr -> S3) go through a local directory as an intermediate step — there is no direct service-to-service transfer.
- **`config s3`** can import credentials from `~/.aws/credentials` (reads the `[default]` profile).
- **iCloud Photos upload:** macOS only — imports into Photos.app via osxphotos, relies on iCloud Photos sync to upload to cloud. No cross-platform upload API exists.
- **iCloud Photos authentication:** Requires Apple ID with 2FA. Session cookies expire ~2 months. Advanced Data Protection must be disabled.

## Feature overview

Details on the features can be read in README.md

## Reminders

- Use the standard icon for buttons with familiar actions such as copy and refresh.
  Give each icon button an accessible name and a tooltip identifying its action and target.
- Always place a copy-to-clipboard button beside values intended for reuse in the web UI.
  Copy only the value, provide confirmation and select the value for manual copying if
  clipboard access fails. Use the shared helpers in `internal/catalog/web/clipboard.js`.

- Require exact regression coverage for bug fixes. If a change fixes a branch-specific bug, add or
update a test that exercises the exact failing branch through the public entrypoint. Do not accept
tests that only cover adjacent branches or internal helpers when the bug is user-visible at the
exported API.
- Avoid timing-based tests for cancellation, retries, or concurrency. Prefer deterministic hooks,
synchronization points, or injected fakes over sleep/polling-based tests.
- Propagate context end-to-end for long-running commands. When a CLI command uses cmd.Context() or
root signal handling, all downstream loops, file-copy paths, and subprocesses must observe that
context and return cancellation promptly.
- Do not use a fixed http.Client.Timeout on clients that upload or download media bodies. Use http.
DefaultTransport.Clone() and configure connect/TLS/response-header timeouts, or operation-specific
contexts, so large transfers are not aborted mid-stream.
- Treat retry/backoff arithmetic as boundary-sensitive. Clamp before overflow-prone multiplication,
distinguish retryable vs permanent API failures, and add tests at the real boundary values and
beyond them.
- Keep transfer reporting semantically accurate. Do not report scanned/existing files as successful
transfers, and clearly label limit-truncated runs in logs, summaries, and reports.
- Preserve CLI compatibility and precise user messaging. Renamed commands should keep deprecated
aliases when practical, nested-command warnings should use the full command path, and argument
validators must distinguish missing from extra positional arguments.
- Keep docs and architecture notes implementation-accurate. README, AI agent instructions, and command
examples must reflect actual command names, argument counts, service-specific exceptions, and
runtime behavior.
- Harden tool update scripts for real failure modes. Use curl -sfL (or equivalent), guard platform-
specific installers, and keep tool resolution behavior consistent across commands and setup flows.
- Do not surface non-blocking, out-of-scope nits as failing findings. Performance observations, pre-
existing cleanup, and optional platform enhancements should only fail review when the diff
introduces a concrete user-visible risk.

## API documents that can be helpful

rclone documentation: https://rclone.org/
Flickr API documentation: https://www.flickr.com/services/api/
Google API documentation: https://developers.google.com/photos/library/reference/rest
