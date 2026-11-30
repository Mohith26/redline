#!/bin/sh
# Fetch the upstream source at the pinned commit into ./src (read-only copy for
# Redline's code-reading agents). The running service uses the official image
# pinned in compose.yaml, built by upstream from this same tag.
set -eu
cd "$(dirname "$0")"
rm -rf src
git clone --quiet --depth 1 --branch v13.0.8 --filter=blob:none --sparse https://github.com/PostgREST/postgrest src
git -C src sparse-checkout set src main
test "$(git -C src rev-parse HEAD)" = "f9e1af2fa55dbc9f505e11814aaf90ddf7ec3659"
rm -rf src/.git
# Agents read production code only: drop tests, test data and mocks.
find src \( -name "*_test.go" -o -name "*_test.hs" \) -delete
find src -depth -type d \( -name testdata -o -name mocks -o -name test -o -name tests \) -exec rm -rf {} +
echo "fetched PostgREST/postgrest@v13.0.8 (f9e1af2fa55dbc9f505e11814aaf90ddf7ec3659) into $(pwd)/src"
