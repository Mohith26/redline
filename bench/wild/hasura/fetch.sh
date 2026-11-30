#!/bin/sh
# Fetch the upstream source at the pinned commit into ./src (read-only copy for
# Redline's code-reading agents). The running service uses the official image
# pinned in compose.yaml, built by upstream from this same tag.
set -eu
cd "$(dirname "$0")"
rm -rf src
git clone --quiet --depth 1 --branch v2.51.9 --filter=blob:none --sparse https://github.com/hasura/graphql-engine src
git -C src sparse-checkout set server/src-lib/Hasura/Backends/Postgres/Connection server/src-lib/Hasura/Server server/src-exec server/src-lib/Hasura/GraphQL/Execute
test "$(git -C src rev-parse HEAD)" = "ff4c853daf2a5b01bc59d8b6e8e2ac3885dcf722"
rm -rf src/.git
# Agents read production code only: drop tests, test data and mocks.
find src \( -name "*_test.go" -o -name "*_test.hs" \) -delete
find src -depth -type d \( -name testdata -o -name mocks -o -name test -o -name tests \) -exec rm -rf {} +
echo "fetched hasura/graphql-engine@v2.51.9 (ff4c853daf2a5b01bc59d8b6e8e2ac3885dcf722) into $(pwd)/src"
