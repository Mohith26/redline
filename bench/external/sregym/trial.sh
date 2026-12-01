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
# Generator outputs (round 2b): rl-load writes its per-request log and agg
# stream to container-local /tmp, not the host bind mount; copied out at the end.
# CPU isolation (round 2): the kind node is pinned to NODE_CPUSET and the load
# generator container to GEN_CPUSET (disjoint), with its own 4-CPU quota and
# GOMAXPROCS=4, so a saturated node cannot starve rl-load's scheduler.
# GEN_CPUSET="" disables pinning (round 1 behavior).
NODE_CPUSET="${NODE_CPUSET-0-3}"; GEN_CPUSET="${GEN_CPUSET-8-11}"
GEN_ARGS=""; [ -n "$GEN_CPUSET" ] && GEN_ARGS="--cpus 4 --cpuset-cpus $GEN_CPUSET -e GOMAXPROCS=4"
NODE=rl-sregym-control-plane
K="/Applications/Docker.app/Contents/Resources/bin/kubectl --context kind-rl-sregym -n blueprint-hotel-reservation --request-timeout=60s"
OUT="out/$LABEL"; rm -rf "$OUT"; mkdir -p "$OUT"
# Measurement gate (round 2b): the Docker VM is shared. Wait (up to 15 min) for
# host load avg < 20 and VM MemAvailable >= 2500 MiB; otherwise skip the trial
# rather than measure a starved generator.
NODE_MEM="${NODE_MEM:-2560m}"
gate_ok(){ l=$(uptime | sed 's/.*load averages*: *//' | awk '{print int($1)}')
  a=$(docker exec $NODE awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo 2>/dev/null)
  echo "gate load=$l vm_avail_mib=$a" >> "$OUT/runner.log"; [ "${l:-99}" -lt 20 ] && [ "${a:-0}" -ge 2500 ]; }
g=0; until gate_ok; do g=$((g+1)); [ $g -ge 45 ] && { echo "SKIPPED gate not met" >> "$OUT/runner.log"; touch "$OUT/DONE"; echo "SKIPPED $LABEL"; exit 3; }; sleep 20; done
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
docker run --rm --name "rl-sregym-warm-$LABEL" --label redline.managed=true --network kind $GEN_ARGS \
  -v "$HERE:/w" -w /w alpine:3.22 sh -c "out/bin/rl-load --target http://$NODE:30080 --rate 20 --rate-end $BASE --duration 45s --timeout-ms 1000 --mix \"\$(cat mix.txt)\" --agg-json $OUT/prewarm.jsonl" >> "$OUT/runner.log" 2>&1
DEADLINE=$(( $(date +%s) + 600 ))
(
  while [ "$(date +%s)" -lt "$DEADLINE" ] && [ ! -f "$OUT/DONE" ]; do
    docker exec $NODE sh -c 'echo "T $(date +%s.%N) $(grep usage_usec /sys/fs/cgroup/cpu.stat | head -1 | cut -d" " -f2) $(cat /sys/fs/cgroup/memory.current)"; for p in $(pgrep -f "_service_process|mongod"); do echo "P $p $(cat /proc/$p/comm) $(cut -d" " -f14,15 /proc/$p/stat) $(grep VmRSS /proc/$p/status | tr -s " " | cut -d" " -f2) $(ls /proc/$p/task | wc -l)"; done' >> "$OUT/sampler.txt" 2>/dev/null
    sleep 2
  done
) &
if [ -n "$NODE_CPUSET" ]; then docker update --memory "$NODE_MEM" --memory-swap "$NODE_MEM" --cpus "$NODE_CPUS" --cpuset-cpus "$NODE_CPUSET" $NODE >/dev/null 2>&1; else docker update --cpus "$NODE_CPUS" $NODE >/dev/null 2>&1; fi
echo "node mem=$NODE_MEM cpus=$NODE_CPUS cpuset=${NODE_CPUSET:-all} generator: ${GEN_ARGS:-unpinned}" >> "$OUT/runner.log"
if [ -n "$TRIG_CPUS" ]; then
  (
    while [ ! -f "$OUT/TRIGGER_ON" ] && [ ! -f "$OUT/DONE" ] && [ "$(date +%s)" -lt "$DEADLINE" ]; do sleep 0.2; done
    [ -f "$OUT/TRIGGER_ON" ] && docker update --cpus "$TRIG_CPUS" $NODE >/dev/null 2>&1 && echo "$(date -u +%FT%T.%NZ) cpu lever: node cpus -> $TRIG_CPUS" >> "$OUT/levers.log"
    while [ ! -f "$OUT/TRIGGER_OFF" ] && [ ! -f "$OUT/DONE" ] && [ "$(date +%s)" -lt "$DEADLINE" ]; do sleep 0.2; done
    docker update --cpus "$NODE_CPUS" $NODE >/dev/null 2>&1 && echo "$(date -u +%FT%T.%NZ) cpu lever: node cpus -> $NODE_CPUS (reverted)" >> "$OUT/levers.log"
  ) &
fi
docker run --rm --name "rl-sregym-load-$LABEL" --label redline.managed=true --network kind $GEN_ARGS \
  -v "$HERE:/w" -v "$HERE/../../../configs:/cfg:ro" -w /w alpine:3.22 \
  sh -c "cp out/bin/rl-load out/bin/sregym-driver2 /tmp/ && /tmp/sregym-driver2 --target http://$NODE:30080 --rl-load /tmp/rl-load --mix-file mix.txt \
  --base-rps $BASE --surge $SURGE --seed $SEED --slo-ms 500 --timeout-ms 1000 \
  --judge-config /cfg/judge.yaml --out /tmp/o --hook-dir $OUT --label $LABEL --hooks --max-wall 560; rc=\$?; cp -r /tmp/o/. $OUT/; exit \$rc" >> "$OUT/runner.log" 2>&1
touch "$OUT/DONE"
# Release VM memory right away: a stuck run leaves the frontend at the node cap.
docker exec $NODE pkill -9 -f frontend_service_process >/dev/null 2>&1 || true
grep VERDICT "$OUT/runner.log"
