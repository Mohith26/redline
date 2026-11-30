#!/bin/sh
# Fetch the upstream source at the pinned commit into ./src (read-only copy for
# Redline's code-reading agents). The running service uses the official image
# pinned in compose.yaml, built by upstream from this same tag.
set -eu
cd "$(dirname "$0")"
rm -rf src
git clone --quiet --depth 1 --branch v2.46.1 --filter=blob:none --sparse https://github.com/dexidp/dex src
git -C src sparse-checkout set cmd server storage/sql pkg
test "$(git -C src rev-parse HEAD)" = "75eb19238e10fc4750e7efb05a4031b254b04029"
rm -rf src/.git
# Agents read production code only: drop tests, test data and mocks.
find src \( -name "*_test.go" -o -name "*_test.hs" \) -delete
find src -depth -type d \( -name testdata -o -name mocks -o -name test -o -name tests \) -exec rm -rf {} +
echo "fetched dexidp/dex@v2.46.1 (75eb19238e10fc4750e7efb05a4031b254b04029) into $(pwd)/src"
