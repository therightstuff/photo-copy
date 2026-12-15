# Contributing to photo-copy

All contributions welcome!

## Architecture

See [CLAUDE.md](CLAUDE.md#architecture) for architecture details.

## Development container

Use **Dev Containers: Reopen in Container** in VS Code. The image includes the
compiler, linter, Python script-test runner, and system rclone. Toolchain images
are pinned by digest in `.devcontainer/Dockerfile`; review and update those pins
when updating the development environment. Only the host `~/.agents` folder is
mounted from your home directory, read/write at `/home/developer/.agents`. No
Docker socket is mounted. Review editor credential forwarding separately. The
Linux container does not support Photos.app uploads.

Codex (`openai.chatgpt`) is declared in `customizations.vscode.extensions`.
Named Docker volumes `photo-copy-vscode-server` and
`photo-copy-vscode-server-insiders` persist `/home/developer/.vscode-server` and
`/home/developer/.vscode-server-insiders`, respectively. This retains installed
extensions and server state across rebuilds without host cache directories.
The Dockerfile initializes both mount targets with ownership for `developer`.
Keep these volumes when removing or rebuilding the container; deleting a volume
removes its cached installations. VS Code and extension updates can still require
new downloads. Codex authentication stored under `~/.codex` is separate and is
not persisted by these volumes.

Ensure the host `~/.agents` directory exists, then use **Dev Containers: Rebuild
Container** to apply the mounts and extension list. The first connection with
these new volumes populates their caches; existing files in the old container's
unmounted server directory are not migrated automatically. This configuration
assumes a local Docker host where `${localEnv:HOME}/.agents` is accessible.

These settings follow the current [named-volume guidance](https://code.visualstudio.com/remote/advancedcontainers/improve-performance)
and [VS Code extension configuration](https://containers.dev/supporting#visual-studio-code).

```bash
# Inside the container
scripts/verify.sh
# Or from the host: build and run checks in the same image
scripts/verify-container.sh
# Focused security regressions while iterating
scripts/verify-container.sh focused
```

The host wrapper mounts Git metadata read-only for verification and does not
forward credentials. Both wrappers stop on failure. Tests use temporary fixtures
and local mock servers; no real accounts are required.

## Build

Requires Go 1.25+.

```bash
go build -o photo-copy ./cmd/photo-copy
```

## Linting and testing

Install golangci-lint ([installation options](https://golangci-lint.run/welcome/install/)):

```bash
# macOS
brew install golangci-lint

# or cross-platform
go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
```

Run linting and unit tests:

```bash
golangci-lint run ./...
go test ./...
```

## Integration tests

Integration tests exercise CLI commands end-to-end against mock HTTP servers for Flickr and Google Photos. They use a build tag and don't run with `go test ./...`:

```bash
go test ./internal/cli/ -tags integration
```

S3 integration testing is not included — S3 operations delegate to rclone, and rclone's own test coverage handles that layer. S3 unit tests cover command arg building, config generation, and binary resolution.

## Updating optional tool binaries

Prefer a trusted system installation (rclone is installed in the devcontainer).
Repository tool binaries are never selected automatically. All tool overrides
must be absolute paths: `PHOTO_COPY_RCLONE_PATH`, `PHOTO_COPY_ICLOUDPD_PATH`, or
`PHOTO_COPY_OSXPHOTOS_PATH`.

The update scripts never execute the existing binary. They require Python 3 for atomic installation and an
independently trusted SHA256SUMS manifest through `PHOTO_COPY_TOOL_CHECKSUMS`.
Each line contains a SHA256 hash and the upstream artifact filename, separated
by whitespace. Do not derive trusted hashes from this checkout's binaries.
For rclone, obtain and authenticate its signed checksums using
[the upstream release-signing instructions](https://rclone.org/release_signing/).
If you cannot authenticate the other tools' artifacts, install them through a
trusted package source instead of these scripts.

```bash
export PHOTO_COPY_TOOL_CHECKSUMS=/absolute/path/to/trusted/SHA256SUMS
./tools-bin/update.sh rclone v1.73.2
```

Artifacts are checked before installation. Installation replaces an existing
symlink rather than writing through it. Explicitly select an installed binary
only after verifying its provenance. Update scripts do not run on container start.

### Supported file types

**Uploads and S3 downloads:** JPEG, PNG, TIFF, GIF, HEIC, WebP, MP4, MOV, AVI, MKV

**Flickr and iCloud downloads:** All file types downloaded as-is from the service.

## License

photo-copy is licensed under the MIT license

