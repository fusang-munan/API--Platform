#!/bin/sh
# Check the host frpc configuration without starting Docker or Nginx.
set -eu

repository_root="$(cd "$(dirname "$0")/.." && pwd)"
LAB_25555_GUARD_ONLY=1 exec sh "${repository_root}/frontend/lab-maintenance/start.sh"
