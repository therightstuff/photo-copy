#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ $# -gt 1 ]]; then
    echo "Usage: scripts/verify.sh [all|focused]" >&2
    exit 2
fi
if [[ "${1:-}" == "--help" || "${1:-}" == "-h" ]]; then
    echo "Usage: scripts/verify.sh [all|focused]"
    exit 0
fi
case "${1:-all}" in
    all)
        python3 tools-bin/update_test.py
        python3 scripts/verify_test.py
        golangci-lint run ./...
        go test ./...
        go test ./internal/cli/ -tags integration -count=1
        go build -o /tmp/photo-copy ./cmd/photo-copy
        python3 scripts/serve_setup_test.py /tmp/photo-copy
        /tmp/photo-copy --help
        ;;
    focused)
        go test ./internal/google ./internal/jpegmeta ./internal/s3 ./internal/icloud ./internal/mp4meta ./internal/rootfile
        python3 tools-bin/update_test.py
        python3 scripts/verify_test.py
        ;;
    *) echo "Usage: scripts/verify.sh [all|focused]" >&2; exit 2 ;;
esac
