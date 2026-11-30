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
# TRIG_CPUS: if set, the trigger also caps the kind node to this many CPUs for
# the trigger window (Redline L3-style capacity lever; stands in for SREGym's
# CPU-stress DaemonSet). The environment value is NODE_CPUS (default 4).
TRIG_CPUS="${7:-}"; NODE_CPUS="${NODE_CPUS:-4}"
NODE=rl-sregym-control-plane
K="/Applications/Docker.app/Contents/Resources/bin/kubectl --context kind-rl-sregym -n blueprint-hotel-reservation --request-timeout=60s"
OUT="out/$LABEL"; rm -rf "$OUT"; mkdir -p "$OUT"
echo "$(date -u +%FT%TZ) reset rpc=$RPC_TIMEOUT/$RPC_ATTEMPTS" > "$OUT/runner.log"
# A previous trial can leave the node saturated (frontend RSS at the node's
# memory cap, apiserver unresponsive). Kill the app processes first so kubelet
# and the apiserver recover, then do a clean rollout restart below.
docker exec $NODE pkill -9 -f _service_process >> "$OUT/runner.log" 2>&1 || true
for i in $(seq 1 60); do $K get configmap rpc >/dev/null 2>&1 && break; sleep 5; done
$K patch configmap rpc --type merge -p "{\"data\":{\"GRPC_CLIENT_TIMEOUT\":\"$RPC_TIMEOUT\",\"GRPC_CLIENT_RETRIES_ON_ERROR\":\"$RPC_ATTEMPTS\"}}" >> "$OUT/runner.log" 2>&1
$K rollout restart deployment >> "$OUT/runner.log" 2>&1
$K rollout status deployment --timeout=240s >> "$OUT/runner.log" 2>&1
sleep 15
$K get configmap rpc -o jsonpath='{.data}' > "$OUT/rpc_config.json"
# Sampler: bounded by a deadline so it never outlives the trial.
# Pre-warm (not judged): ramp from 20 rps to the baseline over 45 s so fresh
# pods, mongo caches and gRPC connections are warm before the judged run.
docker run --rm --name "rl-sregym-warm-$LABEL" --label redline.managed=true --network kind \
  -v "$HERE:/w" -w /w alpine:3.22 sh -c "out/bin/rl-load --target http://$NODE:30080 --rate 20 --rate-end $BASE --duration 45s --timeout-ms 1000 --mix \"\$(cat mix.txt)\" --agg-json $OUT/prewarm.jsonl" >> "$OUT/runner.log" 2>&1
DEADLINE=$(( $(date +%s) + 600 ))
(
  while [ "$(date +%s)" -lt "$DEADLINE" ] && [ ! -f "$OUT/DONE" ]; do
    docker exec $NODE sh -c 'echo "T $(date +%s.%N) $(grep usage_usec /sys/fs/cgroup/cpu.stat | head -1 | cut -d" " -f2) $(cat /sys/fs/cgroup/memory.current)"; for p in $(pgrep -f "_service_process|mongod"); do echo "P $p $(cat /proc/$p/comm) $(cut -d" " -f14,15 /proc/$p/stat) $(grep VmRSS /proc/$p/status | tr -s " " | cut -d" " -f2) $(ls /proc/$p/task | wc -l)"; done' >> "$OUT/sampler.txt" 2>/dev/null
    sleep 2
  done
) &
docker update --cpus "$NODE_CPUS" $NODE >/dev/null 2>&1
if [ -n "$TRIG_CPUS" ]; then
  (
    while [ ! -f "$OUT/TRIGGER_ON" ] && [ ! -f "$OUT/DONE" ] && [ "$(date +%s)" -lt "$DEADLINE" ]; do sleep 0.2; done
    [ -f "$OUT/TRIGGER_ON" ] && docker update --cpus "$TRIG_CPUS" $NODE >/dev/null 2>&1 && echo "$(date -u +%FT%T.%NZ) cpu lever: node cpus -> $TRIG_CPUS" >> "$OUT/levers.log"
    while [ ! -f "$OUT/TRIGGER_OFF" ] && [ ! -f "$OUT/DONE" ] && [ "$(date +%s)" -lt "$DEADLINE" ]; do sleep 0.2; done
    docker update --cpus "$NODE_CPUS" $NODE >/dev/null 2>&1 && echo "$(date -u +%FT%T.%NZ) cpu lever: node cpus -> $NODE_CPUS (reverted)" >> "$OUT/levers.log"
  ) &
fi
docker run --rm --name "rl-sregym-load-$LABEL" --label redline.managed=true --network kind \
  -v "$HERE:/w" -v "$HERE/../../../configs:/cfg:ro" -w /w alpine:3.22 \
  out/bin/sregym-driver --target http://$NODE:30080 --rl-load out/bin/rl-load --mix-file mix.txt \
  --base-rps "$BASE" --surge "$SURGE" --seed "$SEED" --slo-ms 500 --timeout-ms 1000 \
  --judge-config /cfg/judge.yaml --out "$OUT" --label "$LABEL" --hooks --max-wall 560 >> "$OUT/runner.log" 2>&1
touch "$OUT/DONE"
grep VERDICT "$OUT/runner.log"
