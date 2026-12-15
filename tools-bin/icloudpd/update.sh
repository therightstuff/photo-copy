#!/usr/bin/env bash
set -e

ICLOUDPD_VERSION="${1:-1.32.2}"
ICLOUDPD_VERSION="${ICLOUDPD_VERSION#v}"  # Strip leading 'v' if present
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
BIN_DIR="$SCRIPT_DIR"

mkdir -p "$BIN_DIR"

# Never execute the previous checkout's binaries, even to inspect their version.
source "$SCRIPT_DIR/../verify-download.sh"
require_checksums

WORK_DIR=$(mktemp -d)
trap 'rm -rf "$WORK_DIR"' EXIT

BASE_URL="https://github.com/icloud-photos-downloader/icloud_photos_downloader/releases/download/v${ICLOUDPD_VERSION}"

download_icloudpd() {
    local upstream_name="$1"
    local binary_name="$2"

    echo "Downloading icloudpd $ICLOUDPD_VERSION ($upstream_name)..."
    local artifact="icloudpd-${ICLOUDPD_VERSION}-${upstream_name}"
    curl -sfL "${BASE_URL}/${artifact}" -o "$WORK_DIR/$artifact"
    verify_download "$WORK_DIR/$artifact" "$artifact"
    install_verified "$WORK_DIR/$artifact" "$BIN_DIR/$binary_name"
    echo "  -> $binary_name"
}

# Upstream uses "macos" not "darwin", and no arm64 macOS binary exists
download_icloudpd "linux-amd64"     "icloudpd-linux-amd64"
download_icloudpd "linux-arm64"     "icloudpd-linux-arm64"
download_icloudpd "macos-amd64"     "icloudpd-darwin-amd64"

# Windows binary has .exe suffix upstream
echo "Downloading icloudpd $ICLOUDPD_VERSION (windows-amd64)..."
artifact="icloudpd-${ICLOUDPD_VERSION}-windows-amd64.exe"
curl -sfL "${BASE_URL}/${artifact}" -o "$WORK_DIR/$artifact"
verify_download "$WORK_DIR/$artifact" "$artifact"
install_verified "$WORK_DIR/$artifact" "$BIN_DIR/icloudpd-windows-amd64.exe"
echo "  -> icloudpd-windows-amd64.exe"

echo ""
echo "icloudpd $ICLOUDPD_VERSION downloaded."
echo "Files in $BIN_DIR:"
ls -lh "$BIN_DIR"/icloudpd-*
