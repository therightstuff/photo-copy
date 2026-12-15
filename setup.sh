#!/bin/bash
set -e

echo "=== photo-copy setup ==="

# Build photo-copy
echo "Building photo-copy..."
if ! command -v go &> /dev/null; then
    echo "Error: Go is not installed. Install from https://go.dev/dl/"
    exit 1
fi

go build -o photo-copy ./cmd/photo-copy
echo "Built ./photo-copy"

# Tools are selected from PATH or explicit verified executable overrides.
if ! command -v rclone &> /dev/null && [ -z "${PHOTO_COPY_RCLONE_PATH:-}" ]; then
    echo "Warning: install a trusted rclone on PATH for S3, or use the devcontainer."
fi

echo ""
echo "Setup complete! Next step is to configure what you need:"
echo "  - Run './photo-copy config flickr' to set up Flickr credentials"
echo "  - Run './photo-copy config google' to set up Google credentials (only needed for upload)"
echo "  - Run './photo-copy config s3' to set up S3 credentials"
