#!/usr/bin/env bash
# Deploy SREGym's Blueprint Hotel Reservation manifests (pinned upstream copy in
# src/, see README) into the rl-sregym kind cluster.
#   RPC_TIMEOUT / RPC_ATTEMPTS set the rpc ConfigMap. SREGym's drill values are
#   50ms / 30 (inject_rpc_timeout_retries_misconfiguration); its healthy values
#   are 1s / 1.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
K="${KUBECTL:-/Applications/Docker.app/Contents/Resources/bin/kubectl} --context kind-rl-sregym"
NS=blueprint-hotel-reservation
SRC="$HERE/src/BlueprintHotelReservation/kubernetes"
RPC_TIMEOUT="${RPC_TIMEOUT:-50ms}"
RPC_ATTEMPTS="${RPC_ATTEMPTS:-30}"
$K create namespace $NS --dry-run=client -o yaml | $K apply -f -
$K -n $NS apply -f "$SRC/rpc-configmap.yaml"
$K -n $NS patch configmap rpc --type merge -p "{\"data\":{\"GRPC_CLIENT_TIMEOUT\":\"$RPC_TIMEOUT\",\"GRPC_CLIENT_RETRIES_ON_ERROR\":\"$RPC_ATTEMPTS\"}}"
# jaeger/ is skipped: every service dials otel-collector.observe, not this
# jaeger, so it is unused in this setup and would cost about 200 MB.
for d in frontend geo profile rate recommend reservation search user; do
  $K -n $NS apply -f "$SRC/$d"
done
$K -n $NS apply -f "$HERE/manifests/frontend-nodeport.yaml"
$K -n $NS wait --for=condition=available deployment --all --timeout=300s
