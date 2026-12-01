#!/bin/sh
# Incidental observation from fixture seeding (NOT a Redline finding):
# concurrent CreateMemo calls against Postgres return HTTP 500 when Postgres
# aborts the SERIALIZABLE memo transaction (SQLSTATE 40001) and nothing retries.
# Usage (with the target's compose project up, e.g. -p rl-wild-smoke-memos):
#   docker compose -f compose.yaml -p <project> run --rm -T --entrypoint sh \
#     -v "$PWD/repro_concurrent_create.sh:/r.sh:ro" memos-init /r.sh <trial-tag>
# Prints the number of HTTP 500 responses out of 300 creates (10 writers).
set -u
TAG=${1:-t}
API=http://memos:5230
TOKEN=$(wget -q -O - --header 'Content-Type: application/json' --post-data '{"passwordCredentials":{"username":"admin","password":"wild-fixture-pass"}}' $API/api/v1/auth/signin | sed -n 's/.*"accessToken":"\([^"]*\)".*/\1/p')
[ -n "$TOKEN" ] || { echo "no token"; exit 1; }
pids=""
for w in 0 1 2 3 4 5 6 7 8 9; do
  ( n=0; while [ $n -lt 30 ]; do
      if ! wget -q -O /dev/null --header 'Content-Type: application/json' --header "Authorization: Bearer $TOKEN" \
          --post-data "{\"content\":\"repro $TAG $w $n #tag$w\",\"visibility\":\"PUBLIC\"}" "$API/api/v1/memos" 2>/tmp/err.$w.$n; then
        cat /tmp/err.$w.$n
      fi
      n=$((n+1)); done ) > /tmp/out.$w 2>&1 &
  pids="$pids $!"
done
wait $pids
fails=$(cat /tmp/out.* | grep -c '500 Internal Server Error')
other=$(cat /tmp/out.* | grep -v '500 Internal Server Error' | grep -c 'error')
echo "trial=$TAG creates=300 http500=$fails other_errors=$other"
