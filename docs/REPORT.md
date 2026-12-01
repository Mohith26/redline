<!-- inputs: zoo_bug_targets=12, zoo_controls=3, zoo_targets=15, methods=4, budget_runs=30, seeds_full=1, seeds_deep=3, deep_targets=6, reference_grid_targets=4, wild_targets=5, judge.generator_lag_max=0.02 -->

# Redline report (`v0.1.0` MVP)

Every number here comes from a committed file in `results/` and is checked by `tools/numcheck`. A study without a committed result is marked **pending** and carries no number. Results from before the integrity fix (when engine code could see target names) live in `results/superseded/` and are not used.

## Failures and gaps first

- **No benchmark result.** S1 (12 bug targets, 3 controls, 4 methods) has not run on the current engine. I make no claim about detection rates or about agents versus plain search.
- **Zoo validation is incomplete.** 7 of 15 targets have a passing per-target file; `timeoutcascade` and `herdlock` fail, `retrystorm` did not finish, `fanout` was not run, and four more have no result on the current harness (details below).
- **The Fixer has not produced an accepted fix on a committed run.** On mailgate its patch built but crashed the service. The CI-gate demo uses a hand-written fix and says so.
- **The SREGym drill is unresolved** and the **wild runs are partial** (baselines only, no candidates).
- **S4 (core count) is an early measurement** on an older protocol and an older mailgate; a fleet re-run has no committed result.
- **Agent quality numbers below were measured before the citation validator was tightened** (a blank line used to satisfy a quote). Treat them as an upper bound until they are re-run.

## Status at a glance

| study | question | status | source |
|---|---|---|---|
| Zoo validation | do the planted bugs really trigger, and are baselines and controls stable | partial | `results/zoo_validation/*.json` |
| S1 | how often does each method find planted bugs, at what cost | pending | none |
| S2 | does code access help the agents | citation half measured (older validator); detection half pending | `results/S2.json` |
| S3 | local model versus a frontier model | not run (needs an approved spend cap) | none |
| S4 | does the mailgate bug depend on core count | early measurement, older protocol | `results/S4.json` |
| S5 | does the orchestrator resume after crashes | measured in-process | `results/S5.json` |
| S6 | candidate findings on open-source services | partial: baselines only | `results/S6_baseline.json`, `results/S6_wild.json` |
| CI gate | does `redline check` pass on a fix and fail on its revert | shown once on mailgate, with a hand-written fix | `results/S_check_mailgate.json` |
| Sandbox | no egress, toxiproxy on edges | measured | `results/S_sandbox_egress.json`, `results/S_toxiproxy_edge.json` |
| SREGym | metastable drill on Hotel Reservation | unresolved (all trigger runs INCONCLUSIVE) | `results/S_sregym.json` |
| Web | can the topology hold its frame rate | measured | `results/S_web_perf.json` |

## Zoo validation

Rule: a bug target passes when its `truth.yaml` trigger gives an accepted verdict in 3 of 3 conclusive runs and its baseline is STABLE in 3 of 3; a control passes when it is STABLE at baseline and under every applicable known trigger. INCONCLUSIVE runs are replaced by another seed and never count. Fast profile, fresh fleet per run, verdicts from the unchanged judge. Each file records its command and commits.

<!-- src: results/zoo_validation/mailgate.json#result.known_trigger, results/zoo_validation/mailgate.json#result.baseline_rps -->
- **mailgate: pass.** 8 cores, client retries 3 with no backoff, load held at 1.5x of 130 requests per second, 2 replicas hung for 20 s: METASTABLE_STUCK 3 of 3 conclusive (1 INCONCLUSIVE attempt replaced). Baseline STABLE 3 of 3.

<!-- src: results/zoo_validation/sinkhole.json#result.baseline_rps, results/zoo_validation/sinkhole.json#result.known_trigger, results/zoo_validation/sinkhole.json#result.trigger_runs[1].metrics.DurationCollapsedS, results/zoo_validation/sinkhole.json#result.trigger_runs[2].metrics.DurationCollapsedS -->
- **sinkhole: pass.** Least-connections at 120 requests per second, one replica restarted for 30 s: COLLAPSE_RECOVERED 3 of 3, collapsed for 13 to 14 s each time. Baseline STABLE 3 of 3.

<!-- src: results/zoo_validation/poolhog.json#result.known_trigger, results/zoo_validation/poolhog.json#result.baseline_rps -->
- **poolhog: pass.** A 1.8x surge for 30 s over 150 requests per second with client retries 3: METASTABLE_STUCK 3 of 3 conclusive (2 INCONCLUSIVE attempts replaced). Baseline STABLE 3 of 3.
- **clean-go, clean-node: pass.** STABLE 3 of 3 at baseline and under every applicable known trigger from the bug targets.
- **liarhealth, coldstart: pass**, in per-target files from a separate harness run that used a smaller load balancer memory limit and did not check out-of-memory events. The aggregate file `results/zoo_validation.json` does not read their format and lists them as missing.

<!-- src: results/zoo_validation/timeoutcascade.json#result.known_trigger, results/zoo_validation/timeoutcascade.json#result.baseline_rps, results/zoo_validation/timeoutcascade.json#result.baseline_runs[2].metrics.GeneratorLagMean, results/zoo_validation/timeoutcascade.json#result.baseline_runs[3].metrics.GeneratorLagMean -->
- **timeoutcascade: fail.** The trigger (1.6x surge for 30 s over 140 requests per second, 1000 ms client timeout, no retries) gave COLLAPSE_RECOVERED 3 of 3. The baseline arm reached only 2 conclusive STABLE runs in 7 attempts; 5 were INCONCLUSIVE on generator lag (mean lag 4.9% to 47.9% against the 2% gate) on a quiet host. Cause not yet known.
- **herdlock: fail.** The retuned trigger gives METASTABLE_STUCK 3 of 3 where the truth expects COLLAPSE_RECOVERED. The likely cause (abandoned calls still holding slots) is written in the file; it has not been fixed.
- **retrystorm: not validated.** The last committed attempt never started: the Docker build could not reach the image registry. Earlier attempts in the git history had STABLE baselines and METASTABLE_STUCK trigger runs but never 3 conclusive trigger runs.
- **fanout: not run** after a retune. **stampede, unboundq, gcspiral, clean-py:** no result on the current harness.

**Retrystorm truth deviation.** My spec listed METASTABLE_LOAD_RECOVERABLE for retrystorm. With three no-backoff retry layers (up to 4 x 3 x 3 store calls per request) and a store that keeps serving abandoned calls, the storm persists at half load, so load-recoverable is unreachable by construction. `truth.yaml` accepts either METASTABLE class and records the deviation. This loosens what counts as a pass for that one target, which is why I state it here.

## The engine on real runs

<!-- src: results/S_check_mailgate.json#run.redline_tuple -->
- **mailgate, extractor suspects, fast profile.** CONFIRMED_UNEXPLAINED: bad 2 of 2 at the own trigger, controls STABLE 2 of 2, no claimed mechanism signal in the data. Traced edge: load 1.35x at 8 cores, 2 replicas lost, 12 s. A retry-and-timeout hypothesis on the same run was REFUTED (0 of 3 at its own trigger and at escalation).
- **The Fixer on that finding failed.** The local model timed out while the machine was shared, and a redo produced a patch that built but crashed the gateway, so FIX was recorded failed and VERIFY accepted nothing.
- **`redline check` on the exported scenarios.** Unchanged code: PASS. Hand-written fix applied and recorded with `--update`: PASS. Fix reverted: FAIL, but fail-closed on an INCONCLUSIVE repro rerun under host load, not on a clean "verdict worsened". Source: `results/S_check_mailgate.json`.
- **sweep on sinkhole and timeoutcascade.** Both committed demo investigations confirmed a collapse with sweep search (CONFIRMED_UNEXPLAINED, since search carries no mechanism). Source: `results/web_demo_bundles.json`.

## Sandbox measurements

<!-- src: results/S_toxiproxy_edge.json#added_ms, results/S_toxiproxy_edge.json#median_before_ms, results/S_toxiproxy_edge.json#median_during_ms, results/S_toxiproxy_edge.json#median_after_ms -->
- **Toxiproxy edge.** A latency toxic on the gateway to store edge added a median 301.3 ms measured from inside the gateway (1.7 ms before, 303 ms during, 1.3 ms after).
- **No egress.** With egress off, every target container failed a TCP connect and a DNS lookup during a run, at 1 and 3 replicas; with the target's opt-in, both worked. Source: `results/S_sandbox_egress.json`.

## S2: code-access ablation (citation half, older validator)

<!-- src: results/S2.json#summary.with_code -->
With code excerpts in the prompt: 12 of 15 hypotheses cited correctly (80%), and 15 of 15 were schema-valid.

<!-- src: results/S2.json#summary.topology_only -->
With only the ServiceMap topology: 10 of 15 cited correctly (66%), and 15 of 15 were schema-valid.

This measures whether the model's evidence is real, not whether it finds the bug, and it predates the stricter citation validator. The detection comparison is pending with S1.

## S3: model ablation (not run)

A frontier model needs Mohith's key and an approved dollar cap. Neither exists, so the paid providers stay disabled.

## S4: core count on mailgate (early measurement)

<!-- inputs: s4_load_a=1.0, s4_load_b=1.4 -->
<!-- src: results/S4.json#rows[3], results/S4.json#rows[1] -->
At 8 cores, goodput was 0.906 at 1.0x and 0 at 1.4x; at 2 cores it held 1.0 at both. This used a single constant-rate protocol on one replica, before the current protocol and fleet, on an earlier mailgate. It is a first look, not a result.

## S5: orchestrator self-durability (in-process)

<!-- src: results/S5.json#runs.crashes_injected, results/S5.json#pass_ratio -->
The orchestrator test injected 20 crashes at step boundaries and mid-step, and the run resumed to the same final state each time, a pass ratio of 1.0. It uses fake steps (`internal/orch/durability_test.go`). A SIGKILL test of a real `redline run` has no committed result.

## S6: wild runs (partial)

Five pinned open-source services (OpenFGA, Dex, PostgREST, Memos, Hasura) were STABLE 3 of 3 at baseline under the Redline fleet (`results/S6_baseline.json`). Sweeps on OpenFGA, PostgREST, and Dex confirmed no hypothesis; every bad verdict seen recovered. No valid team run exists. There are no candidate findings, and nothing was reported to any maintainer (`results/S6_wild.json`).

## SREGym drill (unresolved)

<!-- src: results/S_sregym.json#trials[5].generator_lag_mean, results/S_sregym.json#trials[8].generator_lag_mean, results/S_sregym.json#trials[10].generator_lag_mean, results/S_sregym.json#trials[11].generator_lag_mean, results/S_sregym.json#trials[12].generator_lag_mean, results/S_sregym.json#trials[5].surge -->
On SREGym's retry-storm drill on Hotel Reservation under kind, a 3x surge with the node capped to one core left goodput at 0 through recovery and the hysteresis probe in 5 of 5 runs. All five were INCONCLUSIVE on generator lag (2.1%, 3.0%, 5.9%, 22.9%, 16.5%) because the Docker VM stalled for seconds at a time. The Section 8.3 outcome is UNRESOLVED and no confirmation is claimed.

## OSDI'22 Retry adapter (ran once)

<!-- src: results/osdi22_retry.json#results, results/osdi22_retry.json#trigger.duration_s -->
The upstream Retry example from Huang et al. ran locally through my adapter: 14,713 requests, 4,713 errors, and 10,000 successes during a 60 s CPU throttle on the Mongo primary. This shows the adapter runs, not a reproduction of the paper's figures.

## Web app frame rate

<!-- src: results/S_web_perf.json#fps_mean, results/S_web_perf.json#particles, results/S_web_perf.json#target_fps, results/S_web_perf.json#frames_over_20ms, results/S_web_perf.json#frames --> <!-- inputs: slow_frame_ms=20 -->
With 200 particles on a recorded topology, the canvas averaged 119.63 fps against a 60 fps target, with 1 frame over 20 ms out of 958.

## Cost

Every model call in these results ran on a local Ollama model. LLM spend was zero dollars.

## How to regenerate

- Each results file records the command that produced it.
- Zoo validation: the `command` field in each `results/zoo_validation/<target>.json`.
- After any results change: `go run ./tools/numcheck`. It fails on any number in the docs that no longer matches its source.
