#!/usr/bin/env bash
# Round 2 session: wait for the two sandbox slots (acquired by background
# slot.sh calls writing /tmp/sregym2-slot-a and -b), create the kind cluster
# with the node pinned to CPUs 0-3, deploy, run plan4.txt, then always delete
# the cluster, remove the kind network if empty, and release both slots.
export PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin HOME=/Users/mohithgajjela
HERE="$(cd "$(dirname "$0")" && pwd)"; cd "$HERE"
SLOT=/Users/mohithgajjela/redline/notes/run/slot.sh
END=$(( $(date +%s) + 3*3600 ))
log(){ echo "$(date '+%F %T') $*" | tee -a out/events.log; }
until [ -s /tmp/sregym2-slot-a ] && [ -s /tmp/sregym2-slot-b ]; do
  [ "$(date +%s)" -ge "$END" ] && { log "gave up waiting for slots"; exit 1; }
  for f in /tmp/sregym2-slot-a /tmp/sregym2-slot-b; do [ -s $f ] && $SLOT heartbeat "$(cat $f)"; done
  sleep 10
done
A=$(cat /tmp/sregym2-slot-a); B=$(cat /tmp/sregym2-slot-b); echo "$A $B" > /tmp/sregym-slots
log "slots $A $B acquired"
cleanup(){
  kind delete cluster --name rl-sregym >> out/events.log 2>&1
  n=$(docker network inspect kind --format '{{len .Containers}}' 2>/dev/null)
  [ "$n" = "0" ] && docker network rm kind >> out/events.log 2>&1
  $SLOT release "$A"; $SLOT release "$B"
  log "cluster deleted, kind network removed (containers=$n), slots $A $B released"
}
trap cleanup EXIT
kind create cluster --config kind-config.yaml --wait 120s >> out/events.log 2>&1 || { log "kind create failed"; exit 1; }
docker update --memory 3584m --memory-swap 3584m --cpus 4 --cpuset-cpus 0-3 rl-sregym-control-plane >> out/events.log 2>&1
log "node pinned: $(docker inspect rl-sregym-control-plane --format '{{.HostConfig.NanoCpus}} {{.HostConfig.CpusetCpus}} {{.HostConfig.Memory}}')"
./deploy.sh >> out/deploy2.log 2>&1 || { log "deploy failed"; exit 1; }
log "deployed"
rm -f out/STOP
./batch.sh "${1:-plan4.txt}" 3600 >> out/batch4.log 2>&1
log "batch finished"
