#!/usr/bin/env bash
# Launch scripts/s1_bench.sh detached (survives the caller's shell). The driver
# takes an exclusive lock on results/S1.json.lock, so a second launch while one
# is running exits immediately. Progress: `go run ./cmd/redline bench status`
# or tail -f runs/s1.log.
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
mkdir -p "$REPO/runs"
nohup bash "$HERE/s1_bench.sh" </dev/null >>"$REPO/runs/s1.log" 2>&1 &
echo "s1 launched pid=$! log=$REPO/runs/s1.log"
