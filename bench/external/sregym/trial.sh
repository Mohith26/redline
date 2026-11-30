#!/usr/bin/env bash
# One Section 8.1 trial against the Blueprint Hotel Reservation app in the
# rl-sregym kind cluster.
#   trial.sh <label> <base_rps> <surge> <seed> [rpc_timeout] [rpc_attempts]
# Resets the app (rpc ConfigMap set, all deployments restarted), starts a
# per-process sampler inside the kind node (CPU ticks, RSS, threads every 2 s),
# then runs sregym-driver (rl-load + judge) in a container on the kind network.
set -uo pipefail
export PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
HERE="$(cd "$(dirname "$0")" && pwd)"; cd "$HERE"
LABEL="$1"; BASE="$2"; SURGE="$3"; SEED="$4"; RPC_TIMEOUT="${5:-50ms}"; RPC_ATTEMPTS="${6:-30}"
NODE=rl-sregym-control-plane
K="/Applications/Docker.app/Contents/Resources/bin/kubectl --context kind-rl-sregym -n blueprint-hotel-reservation --request-timeout=60s"
OUT="out/$LABEL"; rm -rf "$OUT"; mkdir -p "$OUT"
echo "$(date -u +%FT%TZ) reset rpc=$RPC_TIMEOUT/$RPC_ATTEMPTS" > "$OUT/runner.log"
$K patch configmap rpc --type merge -p "{\"data\":{\"GRPC_CLIENT_TIMEOUT\":\"$RPC_TIMEOUT\",\"GRPC_CLIENT_RETRIES_ON_ERROR\":\"$RPC_ATTEMPTS\"}}" >> "$OUT/runner.log" 2>&1
$K rollout restart deployment >> "$OUT/runner.log" 2>&1
$K rollout status deployment --timeout=240s >> "$OUT/runner.log" 2>&1
sleep 15
$K get configmap rpc -o jsonpath='{.data}' > "$OUT/rpc_config.json"
# Sampler: bounded by a deadline so it never outlives the trial.
DEADLINE=$(( $(date +%s) + 600 ))
(
  while [ "$(date +%s)" -lt "$DEADLINE" ] && [ ! -f "$OUT/DONE" ]; do
    docker exec $NODE sh -c 'echo "T $(date +%s.%N) $(grep usage_usec /sys/fs/cgroup/cpu.stat | head -1 | cut -d" " -f2) $(cat /sys/fs/cgroup/memory.current)"; for p in $(pgrep -f "_service_process|mongod"); do echo "P $p $(cat /proc/$p/comm) $(cut -d" " -f14,15 /proc/$p/stat) $(grep VmRSS /proc/$p/status | tr -s " " | cut -d" " -f2) $(ls /proc/$p/task | wc -l)"; done' >> "$OUT/sampler.txt" 2>/dev/null
    sleep 2
  done
) &
docker run --rm --name "rl-sregym-load-$LABEL" --label redline.managed=true --network kind \
  -v "$HERE:/w" -v "$HERE/../../../configs:/cfg:ro" -w /w alpine:3.22 \
  out/bin/sregym-driver --target http://$NODE:30080 --rl-load out/bin/rl-load --mix-file mix.txt \
  --base-rps "$BASE" --surge "$SURGE" --seed "$SEED" --slo-ms 500 --timeout-ms 1000 \
  --judge-config /cfg/judge.yaml --out "$OUT" --label "$LABEL" --hooks --max-wall 560 >> "$OUT/runner.log" 2>&1
touch "$OUT/DONE"
grep VERDICT "$OUT/runner.log"
