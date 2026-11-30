#!/bin/bash
# Runs `redline run` on each wild target with --method team (Ollama) and
# --method sweep, one at a time, inside one sandbox slot held by the caller.
# Usage: bench/wild/run_wild.sh <redline-binary> <target>... (from the repo root)
# Logs and per-investigation dirs go to bench/wild/.runs/redline/.
set -u
BIN=$1; shift
OUT=bench/wild/.runs/redline
mkdir -p "$OUT/logs"
for t in "$@"; do
  for m in team sweep; do
    log="$OUT/logs/$t-$m.log"
    [ -f "$OUT/logs/$t-$m.done" ] && continue
    cmd=("$BIN" run "bench/wild/$t" --method "$m" --llm ollama --profile fast --budget-runs 12 --detect-only --deadline 40m --seed 1 --runs-dir "$OUT")
    echo "${cmd[*]}" > "$OUT/logs/$t-$m.cmd"
    echo "== $(date '+%F %T') start $t $m" >> "$OUT/logs/driver.log"
    "${cmd[@]}" > "$log" 2>&1
    rc=$?
    echo "$rc" > "$OUT/logs/$t-$m.done"
    echo "== $(date '+%F %T') end $t $m rc=$rc" >> "$OUT/logs/driver.log"
    /Users/mohithgajjela/redline/notes/run/slot.sh heartbeat "${WILD_SLOT:-5}"
  done
done
echo "== $(date '+%F %T') ALL DONE" >> "$OUT/logs/driver.log"
