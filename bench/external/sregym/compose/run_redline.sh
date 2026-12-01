#!/usr/bin/env bash
# One `redline run --method sweep` on the compose twin (1 sandbox slot).
export PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin HOME=/Users/mohithgajjela
REPO="$(cd "$(dirname "$0")/../../../.." && pwd)"; cd "$REPO"
SLOT=/Users/mohithgajjela/redline/notes/run/slot.sh
LOG=bench/external/sregym/out/redline_run.log
S=$($SLOT acquire SREGYM2-compose); echo "$(date) slot $S" >> $LOG
( for i in $(seq 1 12); do sleep 600; $SLOT heartbeat $S; done ) &
./bin/redline run bench/external/sregym/compose --profile fast --method sweep --llm none --replicas 1 \
  --detect-only --budget-runs 8 --deadline 50m --runs-dir runs >> $LOG 2>&1
echo "$(date) redline exit $?" >> $LOG
docker ps -a --filter label=redline.investigation --format '{{.Names}} {{.Labels}}' | grep -i sregym >> $LOG
$SLOT release $S; echo "$(date) slot $S released" >> $LOG
