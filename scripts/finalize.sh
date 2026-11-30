#!/usr/bin/env bash
# finalize.sh is the lead's path to DONE. Run it when:
#   - results/S1.json has >=60 cells
#   - results/zoo_validation.json is committed
#   - results/S4.json has multi-core goodput data
#
# What it does:
#   1. go test ./... passes
#   2. regenerate docs/BENCH.md via tools/bench-report
#   3. numcheck README + docs
#   4. run scripts/audit_gate.sh; exit non-zero on failure
#   5. git commit the regenerated docs
#   6. do NOT touch notes/run/DONE here; the user picks the moment to write
#      it since Section 0A.7 requires the lead's conscious decision.
set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
cd "$REPO"

echo "[1] make test"
if ! make test >/dev/null 2>&1; then
  echo "  make test failed" >&2
  exit 1
fi

echo "[2] regenerate docs/BENCH.md"
if [[ ! -x bin/bench-report ]]; then go build -o bin/bench-report ./tools/bench-report >/dev/null 2>&1; fi
./bin/bench-report -in results/S1.json -out docs/BENCH.md
echo

echo "[3] numcheck"
if [[ ! -x bin/numcheck ]]; then go build -o bin/numcheck ./tools/numcheck >/dev/null 2>&1; fi
if ! ./bin/numcheck README.md docs/*.md; then
  echo "  numcheck failed; fix inputs before DONE" >&2
  exit 1
fi

echo "[4] audit gate"
if ! bash scripts/audit_gate.sh; then
  echo "  audit_gate.sh failed; see above" >&2
  exit 1
fi

echo "[5] commit regenerated docs"
git add docs/BENCH.md
if git diff --staged --quiet; then
  echo "  no doc changes"
else
  git commit -m "docs/BENCH.md: regenerate from latest results/S1.json"
  git push origin main
fi

echo
echo "FINALIZE PASSED"
echo "Next: touch notes/run/DONE when you are ready for the audit session."
