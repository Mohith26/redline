#!/bin/sh
# Fetch the upstream source at the pinned commit into ./src (read-only copy for
# Redline's code-reading agents). The running service uses the official image
# pinned in compose.yaml, built by upstream from this same tag.
set -eu
cd "$(dirname "$0")"
rm -rf src
git clone --quiet --depth 1 --branch v1.23.0 --filter=blob:none --sparse https://github.com/openfga/openfga src
git -C src sparse-checkout set cmd internal pkg assets
test "$(git -C src rev-parse HEAD)" = "d67ba7b1d2eaf945cffab3a9129ca1a4c7ad5251"
rm -rf src/.git
# Agents read production code only: drop tests, test data and mocks.
find src \( -name "*_test.go" -o -name "*_test.hs" \) -delete
find src -depth -type d \( -name testdata -o -name mocks -o -name test -o -name tests \) -exec rm -rf {} +
echo "fetched openfga/openfga@v1.23.0 (d67ba7b1d2eaf945cffab3a9129ca1a4c7ad5251) into $(pwd)/src"
