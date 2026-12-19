# Contributing to photo-copy

All contributions welcome!

## Architecture

See [AGENTS.md](AGENTS.md#architecture) for architecture details.

## Development container

Use **Dev Containers: Reopen in Container** in VS Code. The image includes the
compiler, linter, Python script-test runner, and system rclone. Toolchain images
are pinned by digest in `.devcontainer/Dockerfile`; review and update those pins
when updating the development environment. The Linux container does not support
Photos.app uploads.

Named Docker volumes `photo-copy-vscode-server` and
`photo-copy-vscode-server-insiders` persist `/home/developer/.vscode-server` and
`/home/developer/.vscode-server-insiders`, respectively. This retains installed
extensions and server state across rebuilds without host cache directories.
The Dockerfile initializes both mount targets with ownership for `developer`.
Keep these volumes when removing or rebuilding the container; deleting a volume
removes its cached installations. VS Code and extension updates can still require
new downloads.

### Local configuration

The shared [.devcontainer.json](.devcontainer.json) uses named caches and
leaves extensions and Git authentication settings to the developer.
Run `python3 scripts/configure-devcontainer.py --help` on the host, then
run the script with any combination of these options.

| Option | Effect |
| --- | --- |
| `--git-graph` | Install Git Graph. |
| `--codex-extension` | Install the Codex extension. |
| `--ssh-only` | Disable VS Code Git prompts for an existing [SSH setup](#host-git-over-ssh). This leaves remote URLs and keys unchanged. |
| `--share-agents` | Mount the host's `~/.agents` read/write, including personal skills. |
| `--share-codex` | Mount the host's `~/.codex` read/write, including history, settings and file-based credentials. |

Enable sharing only for trusted checkouts on a local Docker host with
`HOME` set and the selected directories already present. Container processes
can read and change the shared files. Login refreshes and sign-outs can
affect the host. The mounts do not expose macOS Keychain.

The generated `.devcontainer/devcontainer.json` takes precedence over the
shared file and is ignored by Git. To pick up updated shared settings, rerun
the generator with `--replace` and every option you want to keep. Remove the
generated file to return to shared defaults. Reopen the folder and run
**Dev Containers: Rebuild Container** after changes. Existing extensions may
remain in the named volumes.

### Verification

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

### Optional Claude pre-commit checks

The upstream [Claude check](.claude/hooks/pre-commit.sh) is available for
trusted checkouts. Registration is local to each developer. To opt in, merge
the following into `.claude/settings.local.json` without replacing existing
hooks. The script checks Bash tool input for the words `git` and `commit`,
so it can also run for commands that mention both words.

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "\"$CLAUDE_PROJECT_DIR\"/.claude/hooks/pre-commit.sh",
            "statusMessage": "Running lint and tests before commit..."
          }
        ]
      }
    ]
  }
}
```

## Host Git over SSH

The image includes OpenSSH clients. The configuration leaves `SSH_AUTH_SOCK`
unset so VS Code Dev Containers can inject its forwarded agent socket; it also
allows the Git configuration VS Code copies from the host to be used. The SSH
key remains in the host agent. Container processes can ask that agent to
authenticate while forwarding is active. No `~/.ssh` mount is needed.

On your host, check the agent and add your key if needed:

```bash
ssh-add -l
# If no key is loaded, add your default key (or supply your chosen key path).
ssh-add
```

Then run **Dev Containers: Rebuild Container** and open a new container terminal:

```bash
ssh-add -l
# Read-only repository access check using the existing SSH origin URL.
git ls-remote origin HEAD
```

The host and container agent should show the same loaded key fingerprints.
Use an SSH Git remote, such as `git@github.com:OWNER/REPOSITORY.git`. If the host
agent is unavailable, start it and load your key on the host before reconnecting
VS Code. Private key files, passphrases, and agent identity output do not belong
in this repository. This setup follows
[VS Code's SSH-agent forwarding guidance](https://code.visualstudio.com/remote/advancedcontainers/sharing-git-credentials#_using-ssh-keys).
The standalone verification wrapper does not forward your real host agent; its
SSH check uses a temporary agent and a synthetic key inside a disposable container.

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


## Local library web app

Build and test inside the devcontainer. Run `scripts/build-host.sh` to choose
and remember the host target, or `scripts/build-host.sh --configure` to change it.
Explicit OS/arch arguments also work for unattended builds. Run the produced
executable from a host terminal; startup offers web setup or terminal prompts.
`serve --web` opens workspace setup directly; `serve --configure` uses prompts.
Both explain and remember the workspace configuration. See
[LOCAL_LIBRARY.md](LOCAL_LIBRARY.md). The production app has no Node dependency.

`go test ./internal/catalog` covers the HTTP API, persistent checkpoints, remembered
labels, conflict resolution, selected batches, cancellation, and mocked AWS
requests. `scripts/verify.sh` also exercises guided startup, editable input,
remembered settings, reconfiguration, cancellation, and build-target selection
through actual pseudo-terminals with synthetic configuration. Bucket creation
uses the synthetic STS/S3 server in `scripts/mock_aws.py`; tests never need a real
AWS profile. SDK tests cover regional creation, ownership controls, default-profile
selection, read-only checks, ambiguous responses and partial failure. `go test -race ./internal/catalog` checks the coordinator's concurrency.

An optional DOM integration check exercises the shipped HTML/JavaScript against
a real local server and synthetic Takeout ZIP. With a trusted Node 24+ installed
inside the devcontainer, install its test-only dependency outside the checkout:

```bash
npm install --prefix /tmp/photo-copy-ui-tools --ignore-scripts jsdom@27.4.0
NODE_PATH=/tmp/photo-copy-ui-tools/node_modules node scripts/test-gallery.cjs
go build -o /tmp/photo-copy ./cmd/photo-copy
NODE_PATH=/tmp/photo-copy-ui-tools/node_modules \
  node scripts/test-library-ui.cjs /tmp/photo-copy
```

The DOM test simulates dialog behavior; it does not validate browser rendering,
video codecs, or layout. Use a real host browser for those checks. No AWS account
or credentials are used by this test.
