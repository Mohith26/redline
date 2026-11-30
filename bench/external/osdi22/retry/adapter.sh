#!/usr/bin/env bash
# Adapter for OSDI'22 Retry_Metastability.
# Replaces the upstream multi-EC2 setup with local docker-compose.
# Trigger shim: docker update --cpus <value> on the primary.
set -euo pipefail

OUT_DIR="${1:-./out}"
mkdir -p "$OUT_DIR"
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$HERE/../../../.." && pwd)"
SRC="$REPO_ROOT/bench/external/osdi22-src/Retry_Metastability"

if [[ ! -d "$SRC" ]]; then
  echo "upstream not found: $SRC"
  echo "clone with:"
  echo "  git clone --depth 1 https://github.com/lexiangh/Metastability $REPO_ROOT/bench/external/osdi22-src"
  exit 2
fi

cd "$HERE"
PROJECT="rl-osdi22-retry-$$"

docker compose -p "$PROJECT" up -d

# Initialize the replica set.
docker compose -p "$PROJECT" exec -T mongo-primary mongosh --quiet --eval '
  rs.initiate({_id:"rs0",members:[
    {_id:0,host:"mongo-primary:27017"},
    {_id:1,host:"mongo-s1:27017"},
    {_id:2,host:"mongo-s2:27017"}
  ]});
'

CPUS="${PRIMARY_CPUS:-0.5}"
DUR="${DUR:-60}"
PRIMARY_CID=$(docker compose -p "$PROJECT" ps -q mongo-primary)
docker update --cpus "$CPUS" "$PRIMARY_CID"

# Run the client for DUR seconds.
docker compose -p "$PROJECT" logs -f --tail=0 client &
LOGS_PID=$!
sleep "$DUR"
kill "$LOGS_PID" || true

docker compose -p "$PROJECT" logs client > "$OUT_DIR/client.log" || true
docker compose -p "$PROJECT" down -v
echo "wrote $OUT_DIR/client.log"
