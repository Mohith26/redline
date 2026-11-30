<!-- inputs: zoo_bug_targets=12, zoo_controls=3, methods=4, budget_runs=30, seeds_full=1, seeds_deep=3, deep_targets=6, reference_grid_targets=4, wild_targets=5 -->

# Redline report

This is the results report. Every number in it comes from a file in `results/` and is checked by `tools/numcheck`. A study without a committed result is marked **pending** and carries no number. Results produced before the integrity fix (when engine code could see target names) live in `results/superseded/` and are not used here.

## Status at a glance

| study | question | status | source |
|---|---|---|---|
| S1 | how often does each method find planted bugs, at what cost | pending | `results/S1.json` |
| Zoo validation | do the planted bugs really trigger, and are baselines and controls stable | pending (partial run) | `results/zoo_validation.json` |
| S2 | does code access help the agents | citation half measured; detection half pending | `results/S2.json` |
| S3 | local model versus a frontier model | not run (needs an approved spend cap) | none |
| S4 | does the mailgate bug depend on core count | first measurement on an older protocol; re-run pending | `results/S4.json` |
| S5 | does the orchestrator resume to the same verdicts after crashes | measured in-process; full SIGKILL test pending | `results/S5.json` |
| S6 | candidate findings on open-source services | pending (stretch) | none |
| OSDI'22 Retry | does the upstream example run through my adapter | ran once | `results/osdi22_retry.json` |
| Agents | schema validity and citation accuracy of local-model hypotheses | measured | `results/agents_llm_report.json` |
| Web | can the topology hold its frame rate | measured | `results/S_web_perf.json` |

## Failures and gaps first

- No benchmark result exists yet on the current engine. Any claim about recall, precision, or the value of the agents waits for S1.
- Zoo validation is partial. Until a target passes it, a bench cell on that target does not count.
- The engine's fleet does not run toxiproxy, so the dependency latency, dependency error, and partition levers are skipped in investigations (see `docs/DESIGN.md`).
- S4 was measured before the current judge protocol and before a load balancer fix that changed how upstream failures are counted. It is reported below only as a first look.
- S5 covers the orchestrator package with fake steps. It does not yet kill a real `redline run`.
- The detector that logs instruction-like text found in target repositories is not implemented.

## S1: main benchmark (pending)

What it will report, per method (M0 random, M1 sweep, M2 single agent, M3 team) and per target, with the same run budget for every method (30 trials, fast profile):

- **Found**: the expected bad verdict was CONFIRMED (or CONFIRMED_UNEXPLAINED).
- **Mechanism correct**: the confirmed hypothesis class matches the target's `truth.yaml` class and cites a line inside its truth range. M0 and M1 carry no mechanism and score Found only.
- **Runs to first confirmation**, wall time, LLM tokens, and dollars (0 for local models).
- **False positives**: confirmed findings on the 3 clean controls.
- **Edge accuracy**: the traced redline tuple against a dense reference grid, for 4 targets.
- **Aggregates**: recall (found over the 12 bug targets), mechanism accuracy, precision (true findings over all confirmed), median runs to first confirmation, with min and max across seeds.

Plan: the full matrix at 1 seed, then 3 seeds for M1 and M3 on the 6 most informative targets. The table in `docs/BENCH.md` is generated from `results/S1.json` by `tools/bench-report`. If the agents tie plain search on finding bugs, this section will say so, and the agents' value will be judged on what search cannot do: explaining the mechanism and writing a fix that passes verify.

## Zoo validation (pending)

A bug target passes when its `truth.yaml` trigger gives the expected verdict in 3 of 3 runs and its baseline is STABLE in 3 of 3. A control passes when it is STABLE under every applicable trigger from the bug targets. `results/zoo_validation.json` currently records a partial run (its `status` field says so). I will report pass counts here when the run completes.

## Agent output quality (measured)

<!-- src: results/agents_llm_report.json#n, results/agents_llm_report.json#schema_validity_pct, results/agents_llm_report.json#citation_accuracy_pct -->
One suspect hypothesis per zoo target from `qwen2.5:7b` on local Ollama, schema-constrained: 15 targets, schema-valid 100% of the time, with the quoted code found at the cited line 80% of the time.

A hypothesis that fails either check is dropped, never repaired. The per-target rows, including the failing quotes, are in the same file.

## S2: code-access ablation (citation half measured, detection half pending)

<!-- src: results/S2.json#summary.with_code -->
With code excerpts in the prompt: 12 of 15 hypotheses cited correctly (80%), and 15 of 15 were schema-valid.

<!-- src: results/S2.json#summary.topology_only -->
With only the ServiceMap topology: 10 of 15 cited correctly (66%), and 15 of 15 were schema-valid.

This measures whether the model's evidence is real, not whether it finds the bug. The detection comparison (M3 with code against M3 with telemetry and topology only, scored like S1) is pending with S1.

## S3: model ablation (not run)

Running a frontier model needs Mohith's key and an approved dollar cap. Neither exists, so the paid providers stay disabled and S3 is not run.

## S4: core count on mailgate (first measurement, re-run pending)

<!-- inputs: s4_load_a=1.0, s4_load_b=1.4, s4_load_c=2.0, s4_load_d=3.0, s4_load_e=5.0 -->

Goodput fraction at each core count and load multiplier, measured at the commit recorded in the file, with one constant-rate run per cell:

| cores | 1.0x | 1.4x | 2.0x | 3.0x | 5.0x |
|---|---|---|---|---|---|
| 1 <!-- src: results/S4.json#rows[0] --> | 0.545 | 0.539 | 0.043 | 0.000 | 0.000 |
| 2 <!-- src: results/S4.json#rows[1] --> | 1.000 | 1.000 | 1.000 | 1.000 | 1.000 |
| 4 <!-- src: results/S4.json#rows[2] --> | 1.000 | 1.000 | 1.000 | 1.000 | 1.000 |
| 8 <!-- src: results/S4.json#rows[3] --> | 0.906 | 0.000 | 0.000 | 0.000 | 0.000 |

What it suggests: at 8 cores the service tipped over at a load that 2 and 4 cores handled fine. Why it is not a result yet: these runs used the older single-rate protocol (no separate baseline, trigger, and recovery windows), ran before the load balancer started returning 502 on upstream failure, and ran on an earlier version of mailgate. The target has since been retuned for the 6-replica fleet, so the re-run may or may not show the same core-count shape. The re-run on the current protocol and target will replace this table, whatever it shows.

## S5: orchestrator self-durability (measured in-process)

<!-- src: results/S5.json#runs.crashes_injected, results/S5.json#pass_ratio -->
The orchestrator test injected 20 crashes at step boundaries and mid-step, and the run resumed to the same final state each time, a pass ratio of 1.0. The test rebuilds the orchestrator over the same store between sessions with fake steps (`internal/orch/durability_test.go`). The study as planned (SIGKILL of a real `redline run` on a zoo target at 20 points, comparing confirmed findings and verdict classes with an uninterrupted run) is pending.

## S6: wild run (pending, stretch)

Up to 5 open-source HTTP services with their default configs, run only in the local sandbox. Anything found is reported as a candidate finding with a full repro and the commit hash, never as a confirmed bug.

## OSDI'22 Retry adapter (ran once)

<!-- src: results/osdi22_retry.json#results, results/osdi22_retry.json#trigger.duration_s -->
The upstream Retry example from Huang et al. ran locally through my adapter: 14,713 requests, 4,713 errors, and 10,000 successes during a 60 s CPU throttle on the Mongo primary.

The adapter replaces the upstream's EC2 setup with a local Mongo replica set and throttles the primary with `docker update --cpus`. This shows the adapter runs. It is not a reproduction of the paper's figures.

## Web app frame rate (measured)

<!-- src: results/S_web_perf.json#fps_mean, results/S_web_perf.json#particles, results/S_web_perf.json#target_fps, results/S_web_perf.json#frames_over_20ms, results/S_web_perf.json#frames --> <!-- inputs: slow_frame_ms=20 -->
With 200 particles on a recorded topology, the canvas averaged 119.63 fps against a 60 fps target, with 1 frame over 20 ms out of 958.

## Cost

Every model call in these results ran on a local Ollama model. LLM spend was zero dollars.

## How to regenerate

- S1: `redline bench` (see `docs/BENCH.md`), then `tools/bench-report` rewrites the table in `docs/BENCH.md`.
- Each results file records the command that produced it.
- After any results change: `go run ./tools/numcheck`. It fails on any number in the docs that no longer matches its source.
