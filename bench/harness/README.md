# bench/harness (skeleton)

Planned layout. Full implementation belongs to W3 or a later task.

```
bench/harness/
  README.md          # this file
  harness.go         # loads target.yaml, drives a method, writes results
  methods/
    random.go        # M0: uniform random experiments over lever ranges
    sweep.go         # M1: Latin hypercube + logistic-driven refinement
    single.go        # M2: one LLM "all suspect classes at once"
    team.go          # M3: full role split (Cartographer + Suspects + ...)
  cmd/
    bench/main.go    # entry point for `redline bench`
```

## Contracts

- Input per target: `target.yaml` (section 6.4 shape) and the service tree. `truth.yaml` is read only for scoring after the run finishes; it MUST NOT be exposed to methods during the run.
- Each method takes: target dir, run budget (default 30), seed, method config. It drives the orchestrator and returns a result object.
- Each result records: list of confirmed findings with class + file:line, runs used, wall time, llm tokens, llm dollars, exit cause.
- Scoring is a separate pass that compares findings against `truth.yaml`:
  - Found = at least one confirmed finding with `bug_class == truth.bug_class` and location inside `truth.location.line_start..line_end` (M0 and M1 score Found only).
  - False positive = any confirmed finding on a control.

## Exclusion rule (Section 14.1)

The harness must exclude `truth.yaml` from the files the Intake step and the agents can see. Enforce this in intake:
- When cloning / snapshotting a target into the orchestrator workspace, filter out `truth.yaml` and any file prefixed `truth.`.

## Validation (Section 14.1 end)

For each target: run the `known_trigger` from `truth.yaml` 3 times. Must produce `expected_verdict` in 3 of 3. Baseline (no trigger) must be STABLE in 3 of 3. Controls must be STABLE under every zoo bug trigger that applies. Validation is deferred to Wave 2 (after W1 + W2 + W3 land).

## See also

- Section 12 (search and edge tracing) for method definitions.
- Section 14.3 for the exact metrics the harness reports.
