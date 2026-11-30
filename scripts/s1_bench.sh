#!/usr/bin/env bash
# S1 main bench (spec Sections 14.3, 14.4), one resumable driver run.
#
#   Phase 1: all 15 targets x M0 random, M1 sweep, M2 single_agent, M3 team x seed 1
#   Phase 2: M1 sweep and M3 team x seeds 2,3 on 6 targets (PHASE2_TARGETS)
#
# Controls are planned first. Bug targets are benched only if their entry in
# results/zoo_validation.json has pass=true (gated cells are listed by
# `redline bench status` and picked up by the next launch once validated).
# Every cell holds one sandbox slot (notes/run/slot.sh). Re-running this script
# resumes: finished cells with the same engine tree and target tree are
# skipped. Stop gracefully: touch results/S1.json.stop (running cells finish).
#
# Env: S1_PARALLEL (default 2), S1_TIMEOUT (150m), S1_BUDGET (30),
#      S1_MODEL (agent model; default: the engine's default, recorded per cell),
#      PHASE2_TARGETS, S1_EXTRA (extra `redline bench` flags).
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
cd "$REPO"
export PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin:$PATH
PHASE2_TARGETS="${PHASE2_TARGETS:-mailgate,retrystorm,stampede,poolhog,sinkhole,timeoutcascade}"
mkdir -p runs
go build -o runs/s1-driver/redline ./cmd/redline || exit 1
exec ./runs/s1-driver/redline bench \
  --group "all|random,sweep,single_agent,team|1" \
  --group "$PHASE2_TARGETS|sweep,team|2,3" \
  --parallel "${S1_PARALLEL:-2}" --timeout "${S1_TIMEOUT:-150m}" --budget-runs "${S1_BUDGET:-30}" \
  --agent-llm ollama ${S1_MODEL:+--model $S1_MODEL} --require-validated results/zoo_validation.json \
  --out results/S1.json --runs-dir runs/bench --max-wall 96h ${S1_EXTRA:-}
