# Superseded results

Everything in this directory was produced before commit `9e1273c`
(integrity: remove per-target hypothesis dispatch from cmd/redline).

Those runs used the deterministic hypothesis switch inside
`cmd/redline/run.go`, which branched on the zoo target name. Per
Section 0A.8 that leaks the answer key into the system under test and
invalidates any claim about M2 / M3 agent performance on the zoo.

The replacement runs live in `results/` under the same names and were
produced after the integrity fix.

## S1.json.pre-validation-2

The 62-cell `results/S1.json` left untracked in the main checkout on Nov 30
(last written 08:07). It predates the zoo fleet validation (ws/zoo2) and the
engine rework (ws/engine2), and 47 of its cells ended in under 0.01 s, so no
investigation ran for them. It is kept here for the record only. The new S1 is
produced by `scripts/s1_bench.sh` (bench/harness/runner.go), which records the
engine and target tree hashes in every cell.
- S_check_retrystorm.json: superseded by results/S_check_mailgate.json (old check compared overall goodput on a load-only path; the engine-backed check replaces it).
