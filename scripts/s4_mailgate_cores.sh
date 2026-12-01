#!/usr/bin/env bash
# S4 (spec Section 15): mailgate core-count study on the Section 7.2 fleet.
# Baseline throughput and edge position (smallest load multiplier whose known
# trigger gives a bad verdict) at 1, 2, 4 and 8 cores per entry replica.
# Implementation: bench/harness/s4_cores_test.go (same fleet, protocol and
# judge as the zoo validation). Holds one sandbox slot for the whole study.
#
# Usage: scripts/s4_mailgate_cores.sh            (writes results/S4_fleet.json)
#        S4_OUT=results/S4.json S4_LOADS=1.0,1.5,2.0 scripts/s4_mailgate_cores.sh
# Detached: nohup scripts/s4_mailgate_cores.sh > runs/s4.log 2>&1 &
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
SLOT_SH="${REDLINE_SLOT_SCRIPT:-/Users/mohithgajjela/redline/notes/run/slot.sh}"
OUT="${S4_OUT:-results/S4_fleet.json}"
CORES="${S4_CORES:-1,2,4,8}"
LOADS="${S4_LOADS:-1.0,1.25,1.5,1.75,2.0}"
cd "$REPO"
S=""
if [[ -x "$SLOT_SH" ]]; then
  S=$("$SLOT_SH" acquire s4-cores)
  echo "s4: slot $S"
  ( while kill -0 $$ 2>/dev/null; do sleep 300; "$SLOT_SH" heartbeat "$S"; done ) &
  HB=$!
fi
cleanup() {
  [[ -n "${HB:-}" ]] && kill "$HB" 2>/dev/null
  docker compose -p rl-s4-mailgate down -v --remove-orphans >/dev/null 2>&1 || true
  [[ -n "$S" ]] && "$SLOT_SH" release "$S"
}
trap cleanup EXIT
go test -tags=s4cores -run TestS4Cores -count=1 -timeout 240m -v ./bench/harness/ \
  -args --s4-out="$OUT" --s4-cores="$CORES" --s4-loads="$LOADS" --s4-budget-min=230
