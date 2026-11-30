#!/usr/bin/env bash
# Adapter for OSDI'22 GC_Metastability.
# Wraps upstream run.sh. Requires bench/external/osdi22-src/ to be cloned
# (see bench/external/osdi22/README.md). Does NOT modify upstream files.
#
# Usage: adapter.sh <out_dir>
#   out_dir receives: job.csv, gc.csv, verdict.txt (if analysis script runs)
set -euo pipefail

OUT_DIR="${1:-./out}"
mkdir -p "$OUT_DIR"

REPO_ROOT="$(cd "$(dirname "$0")/../../../.." && pwd)"
SRC="$REPO_ROOT/bench/external/osdi22-src/GC_Metastability"

if [[ ! -d "$SRC" ]]; then
  echo "upstream not found: $SRC"
  echo "clone with:"
  echo "  git clone --depth 1 https://github.com/lexiangh/Metastability $REPO_ROOT/bench/external/osdi22-src"
  exit 2
fi

IMG="redline-osdi22-gc:managed"

# Build the upstream image under the managed label scope.
docker build --platform linux/amd64 \
  --label redline.managed=true \
  -t "$IMG" "$SRC"

CID="rl-osdi22-gc-$$"
trap 'docker rm -f "$CID" >/dev/null 2>&1 || true' EXIT

# Launch the container matching upstream run.sh invocation shape
# ./run.sh 220 -1 1200 0 256m  (duration, workload knobs, heap)
DUR="${DUR:-220}"
HEAP="${HEAP:-256m}"
docker run -d --platform linux/amd64 \
  --label redline.managed=true \
  --name "$CID" \
  --memory 1g \
  "$IMG" \
  sleep "$DUR"

# Copy upstream run.sh and run it inside, patched to strip sudo.
docker exec "$CID" sh -c 'cd /app && sed "s/sudo //g" run.sh > run.local.sh && chmod +x run.local.sh' || true
docker exec "$CID" sh -c "cd /app && ./run.local.sh ${DUR} -1 1200 0 ${HEAP}" || true

# Collect outputs.
docker cp "$CID":/app/job.csv "$OUT_DIR/job.csv" 2>/dev/null || true
docker cp "$CID":/app/gc.csv  "$OUT_DIR/gc.csv"  2>/dev/null || true

echo "wrote $OUT_DIR/job.csv and $OUT_DIR/gc.csv"
