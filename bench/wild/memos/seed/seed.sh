#!/bin/sh
# Test fixture: start one Memos process, create the first (admin) user and
# 1000 public memos with ids m0..m999 through the public API, then stop.
set -eu
API=http://127.0.0.1:5230
/usr/local/memos/memos &
PID=$!
i=0; until wget -q -O /dev/null $API/healthz; do i=$((i+1)); [ $i -gt 120 ] && exit 1; sleep 1; done
post(){ wget -q -O - --header 'Content-Type: application/json' ${3:+--header "Authorization: Bearer $3"} --post-data "$2" "$API$1"; }
if ! wget -q -O /dev/null "$API/api/v1/memos/m999"; then
  post "/api/v1/users?userId=admin" '{"username":"admin","password":"wild-fixture-pass","role":"ADMIN"}' >/dev/null || true
  TOKEN=$(post /api/v1/auth/signin '{"passwordCredentials":{"username":"admin","password":"wild-fixture-pass"}}' | sed -n 's/.*"accessToken":"\([^"]*\)".*/\1/p')
  [ -n "$TOKEN" ] || { echo "no token"; exit 1; }
  words="alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november oscar papa quebec romeo"
  pids=""
  for w in 0 1 2 3 4 5 6 7 8 9; do
    ( n=$((w*100)); end=$((n+100))
      while [ $n -lt $end ]; do
        word=$(echo $words | cut -d' ' -f$((n % 18 + 1)))
        t=0
        until post "/api/v1/memos?memoId=m$n" "{\"content\":\"memo $n about #$word and some text\",\"visibility\":\"PUBLIC\"}" "$TOKEN" >/dev/null \
            || wget -q -O /dev/null "$API/api/v1/memos/m$n"; do
          t=$((t+1)); [ $t -ge 5 ] && exit 1; echo "retry m$n"; sleep 1
        done
        n=$((n+1))
      done ) &
    pids="$pids $!"
  done
  wait $pids
fi
wget -q -O /dev/null "$API/api/v1/memos/m999"
echo "seeded 1000 public memos"
kill $PID; wait $PID 2>/dev/null || true
exit 0
