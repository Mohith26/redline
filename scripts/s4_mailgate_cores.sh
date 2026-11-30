#!/usr/bin/env bash
# S4: mailgate goodput and edge position as a function of CPU cores.
#
# Baseline rate from bench/targets/mailgate/target.yaml. For each cores value
# in {1,2,4,8} we bring up the fleet with a compose override that sets
# `deploy.resources.limits.cpus` on the gateway service, then drive rl-load at
# 1.0x baseline for 30 s and at 1.4x for 30 s, and record goodput for both.
#
# Writes results/S4.json (overwriting). Does not use `redline run` because
# redline run's lever wiring reconfigures too much for a quick cores sweep.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
RL_LOAD="$REPO/bin/rl-load"
TARGET_DIR="$REPO/bench/targets/mailgate"

if [[ ! -x "$RL_LOAD" ]]; then
  echo "building rl-load"
  (cd "$REPO" && go build -o bin/rl-load ./cmd/rl-load)
fi

RESULTS="$REPO/results/S4.json"
TMP="$(mktemp -d)"

# Parse baseline_rps from target.yaml. Keep it simple: grep the key.
BASELINE_RPS=$(awk -F': *' '/^  baseline_rps:/{print $2; exit}' "$TARGET_DIR/target.yaml" | tr -d '"')
if [[ -z "$BASELINE_RPS" ]]; then
  BASELINE_RPS=400
fi
echo "baseline_rps = $BASELINE_RPS"

echo "[" > "$RESULTS.tmp"
first=1

for CORES in 1 2 4 8; do
  echo "=== cores=$CORES ==="
  OVERRIDE="$TMP/compose-override-$CORES.yaml"
  cat > "$OVERRIDE" <<EOF
services:
  gateway:
    deploy:
      resources:
        limits:
          cpus: "$CORES"
    cpus: $CORES
    # Let Docker assign a free host port so S4 does not collide with other
    # fleets that already bind :8080 (W_ZOO validations, etc).
    ports: !override
      - "8080"
EOF
  PROJ="rl-s4-cores-$CORES-$$"
  docker compose -p "$PROJ" -f "$TARGET_DIR/compose.yaml" -f "$OVERRIDE" down -v --remove-orphans >/dev/null 2>&1 || true
  docker compose -p "$PROJ" -f "$TARGET_DIR/compose.yaml" -f "$OVERRIDE" up -d --build >/dev/null
  # Wait for entry port.
  PORT=$(docker compose -p "$PROJ" -f "$TARGET_DIR/compose.yaml" -f "$OVERRIDE" port gateway 8080 | awk -F: '{print $2}' | head -1)
  for try in $(seq 1 30); do
    if nc -z 127.0.0.1 "$PORT" 2>/dev/null; then break; fi
    sleep 1
  done

  # Baseline @ 1.0x, 30 s.
  BASE_LOG="$TMP/base-$CORES.jsonl"
  "$RL_LOAD" --target "http://127.0.0.1:$PORT" --rate "$BASELINE_RPS" --duration 30s --warmup 5s --slo-ms 500 --retry-max 0 --arrival-seed $CORES --template-seed $CORES --agg-json "$BASE_LOG" --mix "GET:/inbox?user={user}:0.7,POST:/send?user={user}:0.2,GET:/search?user={user}&q={word}:0.1" >/dev/null 2>&1 || true
  BASE_GP=$(awk '{if (match($0,/goodput_2xx_within_slo":[0-9.]+/)) {v=substr($0,RSTART+length("goodput_2xx_within_slo\":"), RLENGTH-length("goodput_2xx_within_slo\":")); sum+=v+0; n++}} END{if (n>0) printf "%.3f", sum/n; else print "0.0"}' "$BASE_LOG")

  # Load @ 1.4x, 30 s.
  LOAD_LOG="$TMP/load-$CORES.jsonl"
  LOAD_RATE=$(echo "$BASELINE_RPS * 1.4" | awk '{print int($1*$3)}' - <<< "")
  LOAD_RATE=$(( BASELINE_RPS * 14 / 10 ))
  "$RL_LOAD" --target "http://127.0.0.1:$PORT" --rate "$LOAD_RATE" --duration 30s --warmup 5s --slo-ms 500 --retry-max 0 --arrival-seed $((CORES+100)) --template-seed $((CORES+100)) --agg-json "$LOAD_LOG" --mix "GET:/inbox?user={user}:0.7,POST:/send?user={user}:0.2,GET:/search?user={user}&q={word}:0.1" >/dev/null 2>&1 || true
  LOAD_GP=$(awk '{if (match($0,/goodput_2xx_within_slo":[0-9.]+/)) {v=substr($0,RSTART+length("goodput_2xx_within_slo\":"), RLENGTH-length("goodput_2xx_within_slo\":")); sum+=v+0; n++}} END{if (n>0) printf "%.3f", sum/n; else print "0.0"}' "$LOAD_LOG")

  if [[ $first -eq 0 ]]; then echo "," >> "$RESULTS.tmp"; fi
  first=0
  cat >> "$RESULTS.tmp" <<EOF
  {"cores": $CORES, "baseline_rps": $BASELINE_RPS, "load_rps": $LOAD_RATE, "goodput_baseline": $BASE_GP, "goodput_at_1_4x": $LOAD_GP}
EOF

  docker compose -p "$PROJ" -f "$TARGET_DIR/compose.yaml" -f "$OVERRIDE" down -v --remove-orphans >/dev/null 2>&1 || true
done

echo "]" >> "$RESULTS.tmp"

cat > "$RESULTS" <<EOF
{
  "study": "S4",
  "title": "mailgate goodput by CPU cores at baseline and at 1.4x",
  "target": "mailgate",
  "run_at": "$(date -u +%Y-%m-%dT%H:%M:%SZ)",
  "redline_commit": "$(cd "$REPO" && git rev-parse HEAD)",
  "rows": $(cat "$RESULTS.tmp")
}
EOF
rm "$RESULTS.tmp"
echo "wrote $RESULTS"
