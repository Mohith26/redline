# Redline Bench

## 1. Zoo (bench/targets/)

Twelve targets with planted bugs plus three clean controls, in Go, Python, and Node. Each target ships a `target.yaml` (service shape + baseline load) and `truth.yaml` (bug class, location range, known trigger, expected verdict). Agents never see `truth.yaml`.

| Target | Lang | Planted bug | Expected verdict |
|---|---|---|---|
| mailgate | Go | global mutex on hot path; worse at 8 cores | METASTABLE |
| retrystorm | Go | client retries x3, no backoff, 2 layers | METASTABLE_LOAD_RECOVERABLE |
| stampede | Python | lookaside cache, no coalescing | METASTABLE |
| poolhog | Node | 4-conn pool, 30 s acquire timeout | COLLAPSE or METASTABLE |
| unboundq | Go | unbounded in-memory queue | METASTABLE |
| sinkhole | Go | least_conn LB + fast-failing replica | COLLAPSE_RECOVERED |
| coldstart | Python | restart wave, no slow start, backlog | METASTABLE_STUCK |
| timeoutcascade | Node | timeout < downstream p99 | COLLAPSE_RECOVERED |
| gcspiral | Go | allocation-heavy + GOMEMLIMIT near set | METASTABLE |
| liarhealth | Python | health check lies while workers wedged | CRASH_LOOP or METASTABLE |
| fanout | Go | fans out to 20 calls, per-call retries | METASTABLE |
| herdlock | Python | thundering herd on refresh token | COLLAPSE_RECOVERED |

Controls: clean-go, clean-py, clean-node (bounded queues, coalescing, backoff).

## 2. External (bench/external/)

- OSDI'22 Metastability: see notes/phase0.md section #6 for build status.
  - GC: direct wrap of upstream run.sh.
  - Retry: compose adapter (3 mongo replicas + 1 Go client).
  - LookasideCache: re-implemented mechanism in the zoo, labeled.

## 3. Methods

- M0 random: uniform random over lever ranges.
- M1 sweep: Latin hypercube + logistic active refinement.
- M2 single agent: one LLM plays all suspect classes.
- M3 team: full role split.

All share Judge, protocol, run budget, confirmation rule.

## 4. Metrics

Per method per target: Found (expected verdict CONFIRMED), Mechanism correct (hypothesis class matches truth.yaml AND cites a line in the truth range), runs to first confirmation, wall time, tokens, dollars (0 local), false positives on controls, edge accuracy (for 4 targets with reference grids).

See results/S1.json after a full run.
