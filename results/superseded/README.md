# Superseded results

Everything in this directory was produced before commit `9e1273c`
(integrity: remove per-target hypothesis dispatch from cmd/redline).

Those runs used the deterministic hypothesis switch inside
`cmd/redline/run.go`, which branched on the zoo target name. Per
Section 0A.8 that leaks the answer key into the system under test and
invalidates any claim about M2 / M3 agent performance on the zoo.

The replacement runs live in `results/` under the same names and were
produced after the integrity fix.
- S_check_retrystorm.json: superseded by results/S_check_mailgate.json (old check compared overall goodput on a load-only path; the engine-backed check replaces it).
