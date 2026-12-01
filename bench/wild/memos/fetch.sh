#!/bin/sh
# Fetch the upstream source at the pinned commit into ./src (read-only copy for
# Redline's code-reading agents). The running service uses the official image
# pinned in compose.yaml, built by upstream from this same tag.
set -eu
cd "$(dirname "$0")"
rm -rf src
git clone --quiet --depth 1 --branch v0.31.0 --filter=blob:none --sparse https://github.com/usememos/memos src
git -C src sparse-checkout set cmd server store internal
test "$(git -C src rev-parse HEAD)" = "2b2192d4e153bd04f1d325b60fd880cf00d68b01"
rm -rf src/.git
# Agents read production code only: drop tests, test data and mocks.
find src \( -name "*_test.go" -o -name "*_test.hs" \) -delete
find src -depth -type d \( -name testdata -o -name mocks -o -name test -o -name tests \) -exec rm -rf {} +
echo "fetched usememos/memos@v0.31.0 (2b2192d4e153bd04f1d325b60fd880cf00d68b01) into $(pwd)/src"
