#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ $# -gt 1 ]]; then
    echo "Usage: scripts/verify-container.sh [all|focused]" >&2
    exit 2
fi
if [[ "${1:-}" == "--help" || "${1:-}" == "-h" ]]; then
    echo "Usage: scripts/verify-container.sh [all|focused]"
    exit 0
fi
case "${1:-all}" in
    all|focused) selection="${1:-all}" ;;
    *) echo "Usage: scripts/verify-container.sh [all|focused]" >&2; exit 2 ;;
esac
docker build -f .devcontainer/Dockerfile -t photo-copy-dev .
python3 scripts/verify-devcontainer.py
docker run --rm --cap-drop=ALL --security-opt=no-new-privileges \
    --mount "type=bind,source=$PWD,target=/workspaces/photo-copy" \
    --mount "type=bind,source=$PWD/.git,target=/workspaces/photo-copy/.git,readonly" \
    --mount type=volume,source=photo-copy-go-modules,target=/home/developer/go \
    --mount type=volume,source=photo-copy-go-build,target=/home/developer/.cache/go-build \
    photo-copy-dev bash scripts/verify.sh "$selection"
