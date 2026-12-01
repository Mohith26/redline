#!/bin/sh
# Test fixture: start one Hasura process, track the two fixture tables and
# publish three RESTified GET endpoints in the metadata catalog, then stop.
set -eu
API=http://127.0.0.1:8080
graphql-engine serve &
PID=$!
i=0; until curl -sf -o /dev/null $API/healthz; do i=$((i+1)); [ $i -gt 120 ] && exit 1; sleep 1; done
md(){ curl -sS -o /dev/null -w '%{http_code} ' -H 'Content-Type: application/json' -d "$1" $API/v1/metadata; }
md '{"type":"pg_track_table","args":{"source":"default","table":{"schema":"public","name":"authors"}}}'
md '{"type":"pg_track_table","args":{"source":"default","table":{"schema":"public","name":"posts"}}}'
md '{"type":"create_query_collection","args":{"name":"wild","definition":{"queries":[
 {"name":"author_by_id","query":"query author_by_id($id: Int!) { authors_by_pk(id: $id) { id name bio } }"},
 {"name":"posts_by_author","query":"query posts_by_author($id: Int!) { posts(where: {author_id: {_eq: $id}}, order_by: {id: desc}, limit: 20) { id title created_at } }"},
 {"name":"search_posts","query":"query search_posts($q: String!) { posts(where: {title: {_like: $q}}, limit: 10) { id title } }"}]}}}'
md '{"type":"create_rest_endpoint","args":{"name":"author_by_id","url":"authors/:id","methods":["GET"],"definition":{"query":{"query_name":"author_by_id","collection_name":"wild"}}}}'
md '{"type":"create_rest_endpoint","args":{"name":"posts_by_author","url":"authors/:id/posts","methods":["GET"],"definition":{"query":{"query_name":"posts_by_author","collection_name":"wild"}}}}'
md '{"type":"create_rest_endpoint","args":{"name":"search_posts","url":"search","methods":["GET"],"definition":{"query":{"query_name":"search_posts","collection_name":"wild"}}}}'
echo
curl -sf -o /dev/null $API/api/rest/authors/7/posts
echo "metadata seeded"
kill $PID; wait $PID 2>/dev/null || true
exit 0
