#!/usr/bin/env bash
# Run inside the devcontainer; produce a self-contained host executable.
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ $# -ne 2 ]]; then
    echo 'Usage: scripts/build-host.sh <darwin|linux|windows> <amd64|arm64>' >&2
    exit 2
fi
case "$1/$2" in
    darwin/amd64|darwin/arm64|linux/amd64|linux/arm64|windows/amd64|windows/arm64) ;;
    *) echo 'Unsupported host OS/architecture' >&2; exit 2 ;;
esac
if [[ ! -f /.dockerenv && ! -f /run/.containerenv ]]; then
    echo 'Run this build inside the devcontainer.' >&2
    exit 1
fi
mkdir -p dist
output="dist/photo-copy-$1-$2"
if [[ "$1" == windows ]]; then output+='.exe'; fi
CGO_ENABLED=0 GOOS="$1" GOARCH="$2" go build -trimpath -o "$output" ./cmd/photo-copy
printf 'Host executable: %s\n' "$output"
