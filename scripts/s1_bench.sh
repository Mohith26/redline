#!/usr/bin/env bash
# S1: redline bench S1 matrix, resumable in background.
#
# Phase 1: all 15 targets x 4 methods (M0 random, M1 sweep, M2 single_agent,
#          M3 team) x 1 seed = 60 cells. Appends to results/S1.json.
#
# Phase 2: only M1 and M3 on 6 informative targets x 3 seeds = 36 cells.
#          Appends to the same file.
#
# Set S1_SKIP_PHASE2=1 to run phase 1 only.
#
# Usage:
#   scripts/s1_bench.sh           # run both phases sequentially
#   scripts/s1_bench.sh &         # background
#   tail -f results/_s1.log        # progress
set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
BIN="$REPO/bin/redline"
RL_LOAD="$REPO/bin/rl-load"
LOG="$REPO/results/_s1.log"
OUT="$REPO/results/S1.json"
RUNS="$REPO/runs/bench"

mkdir -p "$(dirname "$LOG")" "$RUNS"

[[ -x "$BIN" ]]     || (cd "$REPO" && go build -o bin/redline ./cmd/redline)
[[ -x "$RL_LOAD" ]] || (cd "$REPO" && go build -o bin/rl-load ./cmd/rl-load)

echo "=== S1 phase 1 started $(date -u +%Y-%m-%dT%H:%M:%SZ) ===" >> "$LOG"

# All bug targets + 3 controls = 15.
ALL_TARGETS=$(ls "$REPO/bench/targets" | grep -v echo | tr '\n' ',' | sed 's/,$//')
METHODS=random,sweep,single_agent,team

cd "$REPO"
"$BIN" bench \
  --targets "$ALL_TARGETS" \
  --methods "$METHODS" \
  --seeds 1 \
  --out "$OUT" \
  --timeout 25m \
  --runs-dir "$RUNS" \
  --binary "$BIN" \
  --targets-root "$REPO/bench/targets" >> "$LOG" 2>&1

echo "=== S1 phase 1 done $(date -u +%Y-%m-%dT%H:%M:%SZ) ===" >> "$LOG"

if [[ "${S1_SKIP_PHASE2:-0}" = "1" ]]; then
  echo "S1_SKIP_PHASE2=1, skipping phase 2" >> "$LOG"
  exit 0
fi

echo "=== S1 phase 2 started $(date -u +%Y-%m-%dT%H:%M:%SZ) ===" >> "$LOG"
# Section 14.4: 3 seeds for M1 and M3 on 6 most informative targets.
# Pick the 6 that tipped in prior runs plus the hardest two from the untouched
# set so phase 2 covers bug classes fairly.
PHASE2_TARGETS=retrystorm,mailgate,unboundq,poolhog,stampede,herdlock
"$BIN" bench \
  --targets "$PHASE2_TARGETS" \
  --methods sweep,team \
  --seeds 2,3 \
  --out "$OUT" \
  --timeout 25m \
  --runs-dir "$RUNS" \
  --binary "$BIN" \
  --targets-root "$REPO/bench/targets" >> "$LOG" 2>&1

echo "=== S1 phase 2 done $(date -u +%Y-%m-%dT%H:%M:%SZ) ===" >> "$LOG"
