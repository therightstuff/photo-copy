#!/usr/bin/env bash
set -e

RCLONE_VERSION="${1:-v1.73.2}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
BIN_DIR="$SCRIPT_DIR"

mkdir -p "$BIN_DIR"

# Never execute the previous checkout's binaries, even to inspect their version.
source "$SCRIPT_DIR/../verify-download.sh"
require_checksums

WORK_DIR=$(mktemp -d)
trap 'rm -rf "$WORK_DIR"' EXIT

download_rclone() {
    local platform="$1"
    local binary_name="$2"

    echo "Downloading rclone $RCLONE_VERSION for $platform..."

    local url="https://downloads.rclone.org/${RCLONE_VERSION}/rclone-${RCLONE_VERSION}-${platform}.zip"
    curl -sfL "$url" -o "$WORK_DIR/rclone.zip"
    verify_download "$WORK_DIR/rclone.zip" "rclone-${RCLONE_VERSION}-${platform}.zip"
    unzip -q -o "$WORK_DIR/rclone.zip" -d "$WORK_DIR"

    if [[ "$platform" == windows-* ]]; then
        install_verified "$WORK_DIR/rclone-${RCLONE_VERSION}-${platform}/rclone.exe" "$BIN_DIR/$binary_name"
    else
        install_verified "$WORK_DIR/rclone-${RCLONE_VERSION}-${platform}/rclone" "$BIN_DIR/$binary_name"
    fi

    rm -f "$WORK_DIR/rclone.zip"
    rm -rf "$WORK_DIR/rclone-${RCLONE_VERSION}-${platform}"
    echo "  -> $binary_name"
}

download_rclone "linux-amd64"   "rclone-linux-amd64"
download_rclone "linux-arm64"   "rclone-linux-arm64"
download_rclone "osx-amd64"     "rclone-darwin-amd64"
download_rclone "osx-arm64"     "rclone-darwin-arm64"
download_rclone "windows-amd64" "rclone-windows-amd64.exe"
download_rclone "windows-arm64" "rclone-windows-arm64.exe"

echo ""
echo "Rclone $RCLONE_VERSION downloaded for all platforms."
echo "Files in $BIN_DIR:"
ls -lh "$BIN_DIR"/rclone-*
