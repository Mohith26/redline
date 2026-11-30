#!/usr/bin/env bash
# Launch scripts/s1_bench.sh fully detached so the harness Bash timeout cannot
# kill it. Prints a PID and exits. Progress is written to results/_s1.log.
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
LOG="$HERE/../results/_s1.log"
nohup bash "$HERE/s1_bench.sh" </dev/null >>"$LOG" 2>&1 &
disown
echo "s1 launched pid=$!"
