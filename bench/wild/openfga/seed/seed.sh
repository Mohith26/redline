#!/bin/sh
# Test fixture: one store with a fixed id, a small authorization model, and
# 1000 relationship tuples written through the public HTTP API.
set -eu
STORE=01JD0000000000000000000000
API=http://openfga:8080
psql -h db -U fga -d fga -v ON_ERROR_STOP=1 -c \
  "INSERT INTO store (id, name, created_at, updated_at) VALUES ('$STORE', 'wild', now(), now()) ON CONFLICT (id) DO NOTHING;"
i=0; until wget -q -O /dev/null $API/healthz; do i=$((i+1)); [ $i -gt 120 ] && exit 1; sleep 1; done
post(){ wget -q -O - --header 'Content-Type: application/json' --post-data "$2" "$API$1"; }
MODEL=$(post /stores/$STORE/authorization-models '{"schema_version":"1.1","type_definitions":[{"type":"user"},{"type":"group","relations":{"member":{"this":{}}},"metadata":{"relations":{"member":{"directly_related_user_types":[{"type":"user"}]}}}},{"type":"doc","relations":{"owner":{"this":{}},"viewer":{"union":{"child":[{"this":{}},{"computedUserset":{"relation":"owner"}}]}}},"metadata":{"relations":{"owner":{"directly_related_user_types":[{"type":"user"}]},"viewer":{"directly_related_user_types":[{"type":"user"},{"type":"group","relation":"member"}]}}}}]}')
echo "model: $MODEL"
b=0
while [ $b -lt 10 ]; do
  body='{"writes":{"tuple_keys":['
  j=0
  while [ $j -lt 100 ]; do
    n=$((b*100+j)); sep=","; [ $j -eq 0 ] && sep=""
    body="$body$sep{\"user\":\"user:u$n\",\"relation\":\"owner\",\"object\":\"doc:d$n\"}"
    j=$((j+1))
  done
  body="$body]}}"
  post /stores/$STORE/write "$body" >/dev/null || echo "batch $b already written"
  b=$((b+1))
done
echo "seeded store $STORE with 1000 tuples"
