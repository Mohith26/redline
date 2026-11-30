#!/usr/bin/env bash
# Sequential trial batch. Each line of the plan: label base surge seed rpc_timeout rpc_attempts.
# Waits for host load avg < 20 before each trial (same gate as slot.sh) and
# heartbeats the two sandbox slots held for the kind cluster.
export PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin HOME=/Users/mohithgajjela
HERE="$(cd "$(dirname "$0")" && pwd)"; cd "$HERE"
PLAN="$1"; END=$(( $(date +%s) + ${2:-5400} ))
SLOT=/Users/mohithgajjela/redline/notes/run/slot.sh
while read -r label base surge seed to at cpus; do
  [ -z "$label" ] && continue; [ "${label#\#}" != "$label" ] && continue
  [ "$(date +%s)" -ge "$END" ] && { echo "deadline, stop before $label"; break; }
  [ -f out/STOP ] && { echo "STOP file"; break; }
  for s in $(cat /tmp/sregym-slots); do $SLOT heartbeat $s >/dev/null 2>&1; done
  for i in $(seq 1 60); do
    l=$(uptime | sed 's/.*load averages*: *//' | awk '{print int($1)}'); [ "${l:-99}" -lt 20 ] && break; sleep 10
  done
  echo "$(date) start $label load=$(uptime | sed "s/.*load averages*: *//")"
  ./trial.sh "$label" "$base" "$surge" "$seed" "$to" "$at" "$cpus"
done < "$PLAN"
echo "$(date) batch done"
