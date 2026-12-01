#!/bin/bash
# Runs `redline run` on each wild target with --method team (Ollama) and
# --method sweep, one at a time, inside one sandbox slot held by the caller.
# Usage: [METHODS="team sweep"] [TAG=suffix] bench/wild/run_wild.sh <redline-binary> <target>... (from the repo root)
# Logs and per-investigation dirs go to bench/wild/.runs/redline/.
set -u
BIN=$1; shift
OUT=bench/wild/.runs/redline
mkdir -p "$OUT/logs"
for t in "$@"; do
  for m in ${METHODS:-team sweep}; do
    k="$t-$m${TAG:+-$TAG}"
    log="$OUT/logs/$k.log"
    [ -f "$OUT/logs/$k.done" ] && continue
    cmd=("$BIN" run "bench/wild/$t" --method "$m" --llm ollama --profile fast --budget-runs 12 --detect-only --deadline 40m --seed 1 --runs-dir "$OUT")
    echo "${cmd[*]}" > "$OUT/logs/$k.cmd"
    echo "== $(date '+%F %T') start $k ($BIN)" >> "$OUT/logs/driver.log"
    "${cmd[@]}" > "$log" 2>&1
    rc=$?
    echo "$rc" > "$OUT/logs/$k.done"
    echo "== $(date '+%F %T') end $k rc=$rc" >> "$OUT/logs/driver.log"
    /Users/mohithgajjela/redline/notes/run/slot.sh heartbeat "${WILD_SLOT:-5}"
  done
done
echo "== $(date '+%F %T') ALL DONE" >> "$OUT/logs/driver.log"
