#!/usr/bin/env bash
# Optional manual verification entrypoint; not registered as an agent hook.
set -euo pipefail
exec bash "$(dirname "$0")/../../scripts/verify.sh" all
