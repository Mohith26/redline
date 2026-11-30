#!/usr/bin/env bash
# S2 (spec Section 15): code-access ablation, M3 team with code vs topology only.
#
# Arm A (always): SUSPECT-stage ablation with real Ollama calls, scored against
#   the answer key by bench/harness. Writes results/S2_team.json. No Docker.
# Arm B (end to end, only if `redline run` supports --code-access): M3 team
#   cells through the bench runner with --code-access=topology on every bug
#   target, seed 1, into results/S2_e2e_topology.json. The with-code arm is the
#   S1 team cells (same engine tree, same seed), so it is not re-run here.
#
# Usage: scripts/s2_code_access.sh          (detached: nohup ... > runs/s2.log 2>&1 &)
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
cd "$REPO"
MODEL="${S2_MODEL:-qwen2.5:7b}"
echo "s2: arm A (SUSPECT stage) $(date)"
go run ./tools/s2-ablation -root bench/targets -model "$MODEL" -out results/S2_team.json
mkdir -p runs
go build -o runs/s2-redline ./cmd/redline
if ./runs/s2-redline run --help 2>&1 | grep -q -- '-code-access'; then
  echo "s2: arm B (end to end, topology only) $(date)"
  ./runs/s2-redline bench --group "bugs|team|1" --run-arg=--code-access=topology \
    --require-validated results/zoo_validation.json --parallel "${S2_PARALLEL:-2}" \
    --out results/S2_e2e_topology.json --runs-dir runs/bench-s2 --study S2_e2e \
    --title "S2 end to end: M3 team with ServiceMap topology only" --max-wall 48h
else
  echo "s2: arm B skipped: redline run has no --code-access flag (engine owner must add a topology-only SUSPECT input)"
fi
