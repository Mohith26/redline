#!/usr/bin/env bash
# Build the static demo site and publish it to the gh-pages branch.
# Served at https://mohith26.github.io/redline/ (GitHub Pages, branch gh-pages, path /).
set -euo pipefail
REPO="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO"
pnpm --prefix web install --prefer-offline
pnpm --prefix web build:pages
git checkout -- internal/api/dist 2>/dev/null || true
OUT="$(mktemp -d)"
cp -R web/dist-pages/. "$OUT/"
cd "$OUT"
git init -q -b gh-pages
git add -A
git commit -qm "Publish Redline demo site from main $(git -C "$REPO" rev-parse --short HEAD)"
git remote add origin "$(git -C "$REPO" remote get-url origin)"
git push -q -f origin gh-pages
echo "published; GitHub Pages rebuilds in about a minute: https://mohith26.github.io/redline/"
