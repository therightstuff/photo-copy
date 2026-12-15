#!/usr/bin/env bash
# Sourced by tool updaters. Checksums must come from an independently trusted source.
require_checksums() {
    if ! command -v python3 >/dev/null 2>&1; then
        echo "Python 3 is required for atomic tool installation." >&2
        return 1
    fi
    if [[ -z "${PHOTO_COPY_TOOL_CHECKSUMS:-}" || ! -r "$PHOTO_COPY_TOOL_CHECKSUMS" ]]; then
        echo "Set PHOTO_COPY_TOOL_CHECKSUMS to a trusted SHA256SUMS file before updating tools." >&2
        return 1
    fi
}

verify_download() {
    local file="$1" name="$2" expected actual
    expected=$(awk -v name="$name" '$2 == name || $2 == "*" name { print tolower($1) }' "$PHOTO_COPY_TOOL_CHECKSUMS")
    if [[ ! "$expected" =~ ^[[:xdigit:]]{64}$ ]]; then
        echo "Missing or ambiguous SHA256 checksum for $name" >&2
        return 1
    fi
    if command -v sha256sum >/dev/null 2>&1; then
        actual=$(sha256sum "$file")
    else
        actual=$(shasum -a 256 "$file")
    fi
    actual="${actual%% *}"
    if [[ "$actual" != "$expected" ]]; then
        echo "SHA256 checksum mismatch for $name; refusing installation" >&2
        return 1
    fi
}

install_verified() {
    local source="$1" destination="$2" staged
    staged=$(mktemp "${destination}.tmp.XXXXXXXX")
    if ! cp "$source" "$staged" || ! chmod +x "$staged" || ! python3 -c 'import os, sys; os.replace(sys.argv[1], sys.argv[2])' "$staged" "$destination"; then
        rm -f "$staged"
        return 1
    fi
}
