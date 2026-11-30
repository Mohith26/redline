<!-- inputs: ec2_vm_count=4, ubuntu_version=22, php_version=7.2, osdi_year=2022, mongo_replicas=3, controls_per_method=3, reference_targets=4, section_judge=8.3 -->

# Redline Bench

<!-- inputs: methods_count=2, zoo_cores_a=2, zoo_cores_b=8, poolhog_acquire_s=30 -->

Redline Bench measures how well each investigation method (M0 random, M1 sweep, M2 single agent, M3 team) finds planted bugs in a zoo of small services. Agents never see `truth.yaml`.

## Layout

```
bench/
  targets/
    <name>/
      README.md          # describes the service (not the bug)
      compose.yaml       # 2+ service targets; or Dockerfile only for single-service
      Dockerfile         # multi-stage build, Apple Silicon friendly
      src/               # source code
      target.yaml        # entry service, port, replicas, baseline_rps, SLO
      truth.yaml         # bug class + location + known_trigger + expected_verdict
                         # NEVER shown to agents
  external/
    osdi22/
      README.md          # how to clone the upstream repo (gitignored)
      gc/, retry/        # adapters
  harness/
    harness.go           # target.yaml + truth.yaml parsers, cell result writer
```

## Zoo targets

| Target | Lang | Planted bug | Expected verdict |
|---|---|---|---|
| mailgate | Go | global mutex on hot path; worse at 8 cores than 2 | METASTABLE |
| retrystorm | Go | client retries x3 with no backoff at two layers | METASTABLE_LOAD_RECOVERABLE |
| stampede | Python | lookaside cache, no coalescing, flush causes DB overload | METASTABLE |
| poolhog | Node | 4-conn Postgres pool with 30 s acquire timeout | COLLAPSE_RECOVERED |
| unboundq | Go | unbounded in-memory queue | METASTABLE |
| sinkhole | Go | least_conn LB plus fast-failing replica that passes healthz | COLLAPSE_RECOVERED |
| coldstart | Python | restart wave, no slow start, backlog replay | METASTABLE_STUCK |
| timeoutcascade | Node | upstream timeout shorter than downstream p99 | COLLAPSE_RECOVERED |
| gcspiral | Go | allocation-heavy path, GOMEMLIMIT near working set | METASTABLE |
| liarhealth | Python | /healthz lies while worker pool wedged | METASTABLE |
| fanout | Go | 20-way fan-out with per-call retries | METASTABLE |
| herdlock | Python | thundering herd on shared refresh token | COLLAPSE_RECOVERED |

Controls (expected STABLE): clean-go, clean-py, clean-node.

## External targets (OSDI'22)

From https://github.com/lexiangh/Metastability. Clone shallow into `bench/external/osdi22-src/` (gitignored):

```
git clone --depth 1 https://github.com/lexiangh/Metastability bench/external/osdi22-src
```

- `gc/`: direct Dockerfile wrap; adapter runs the upstream `run.sh` and parses `job.csv` / `gc.csv`.
- `retry/`: upstream needed 4 EC2 VMs; adapter composes a local Mongo replica set + Go client and throttles the primary with `docker update --cpus`.
- `lookasidecache`: re-implemented in the zoo as `stampede` because the upstream build does not work on Apple Silicon (bare-VM PHP 7.2). See `bench/external/osdi22/README.md`.

## Running a single target (manual, pre-harness)

Each target builds and boots via its own compose file:

```
cd bench/targets/mailgate
docker compose up --build
curl 'http://localhost:8080/inbox?user=u1'
```

Tear down: `docker compose down -v`. All artifacts carry `redline.managed=true`.

## Validation

Every target's `truth.yaml` names a `known_trigger`. Validation runs each known trigger three times via the harness. Pass criteria:

- Target: `expected_verdict` in 3 of 3 under known_trigger; STABLE in 3 of 3 at baseline.
- Control: STABLE in 3 of 3 under each applicable zoo trigger.

## What agents see

The intake path excludes `truth.yaml` from anything the agents can read. Target READMEs describe the service, not the bug. Tell-tale comments were scrubbed.

## Methods

- M0 random: uniform random experiments over lever ranges.
- M1 sweep: Latin hypercube + logistic active refinement.
- M2 single agent: one LLM covers all suspect classes at once, then the shared Planner and Judge.
- M3 team: Cartographer + per-class Suspect Hunters + Planner + Analyst + Fixer + Reporter.

All methods share the Judge, the open-loop traffic generator, the same run budget, and the same confirmation rule (Section 8.3). Per-method-per-target metrics: Found (expected verdict CONFIRMED), Mechanism correct (hypothesis class matches truth.yaml AND cites a line inside the truth range), runs to first confirmation, wall time, tokens, dollars (0 local), false positives on controls, edge accuracy (for 4 reference-gridded targets).

See `results/S1.json` after a full run.

## Bench results

The S1 results table below is regenerated from `results/S1.json` by
`./bin/bench-report`. The pre-integrity-fix matrix (commit `26af7a3`) was
moved to `results/superseded/`; see `results/superseded/README.md`.

<!-- BENCH_RESULTS_BEGIN -->
## S1 results

Not run yet on the validated zoo and the current engine. `scripts/s1_bench.sh` writes results/S1.json and `go run ./tools/bench-report` regenerates this section from it.
<!-- BENCH_RESULTS_END -->





See `notes/FINAL_REPORT.md` for the complete session log.
