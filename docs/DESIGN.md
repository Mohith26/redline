<!-- inputs: judge.stable_frac=0.9, judge.collapse_frac=0.5, judge.collapse_win_s=5, judge.recovery_frac=0.9, judge.baseline_cv_max=0.05, judge.generator_lag_max=0.02, judge.hysteresis_frac=0.9 -->
<!-- inputs: warmup_s=30, baseline_s=30, trigger_min_s=5, trigger_max_s=120, recovery_min_s=60, recovery_mult=4, rec_tail_s=30, hyst_low_s=30, hyst_back_s=60, hyst_load=0.5, fast_scale=0.4, early_rec_s=5, fast_trigger_min_s=3 -->
<!-- inputs: lease_ttl_s=15, renew_s=5, budget_runs=30, budget_tokens=400000, citation_window_lines=3, max_suspect_files=5, max_fix_files=3, max_fix_edits=4, edge_grid_standard=5, edge_grid_fast=3, load_max=4.0, esc_surge=1.25, esc_dur=1.5, lb_timeout_floor_ms=100, lb_health_ms=1000, lb_health_timeout_ms=300, goodput_reg=2%, p99_reg=10%, check_margin=15%, seeds_own=11, seeds_own_2=12, seeds_own_3=13, seeds_esc=21, seeds_esc_2=22, seeds_esc_3=23 -->
<!-- inputs: sweep_screen=6, sweep_rounds=6, sweep_load_min=1.0, sweep_load_max=3.0, sweep_dur_min=10, sweep_dur_max=60, sweep_dims=7, cpu_sat_pct=95%, gc_cpu=80%, gc_mem=90%, pool_p99=5x, pool_cpu=50%, dep_spike=3x, dep_tail_s=10, mem_growth=1.5x, lat_rise=3x, lat_rise_first=2x, retries_amp=2x, retries_floor=5%, cores_margin=0.05, prior_floor=0.1, edge_axis_mult=1.25x -->

# Redline design

This is how Redline works on the current `main`. Every rule names the file that implements it, so you can check me. Where the code differs from my original plan, I say so.

## Architecture

```
 local target dir -> INTAKE -> BUILD -> FLEET_UP -> BASELINE -> MAP -> SUSPECT -> PLAN
                                                                                   |
   REPORT <- VERIFY <- FIX <- TRACE <------------------------------------------- TEST
     |
     +-> finding.json, repro scenario, replay bundle, edge_map.json, verify.json
         -> web app (redline serve), CI gate (redline check), MCP server (redline mcp)
```

The pieces:

- **CLI and engine**: `cmd/redline`. `run.go` wires the state machine, `stages.go` holds BASELINE through REPORT, `protocol.go` runs one experiment, `teststage.go` applies the confirmation rule and the search methods, `trace.go` does TRACE and VERIFY, `fix.go` does FIX, and `fleet.go` builds the fleet.
- **Load balancer**: `cmd/rl-lb`, a Go reverse proxy that runs as a container. Policies `round_robin`, `least_conn`, and `random`; optional passive outlier ejection and active health checks; a per-try upstream timeout; an optional retry on the next upstream; a 502 when the upstream fails. Its config can be replaced at run time through its control port (lever L12).
- **Traffic generator**: `cmd/rl-load`, an open-loop generator. Arrivals follow a Poisson schedule at the target rate and never wait for responses, so a slow service cannot slow the offered load down. Closed-loop generators do slow down, which hides exactly the failures Redline looks for. rl-load models client timeouts and retries with configurable backoff, fills request templates from seeded generators, writes a compact per-request record log and a per-second aggregate, and exposes a control endpoint so the engine can change the rate at window edges.
- **Judge**: `internal/judge`. The deterministic classifier (`judge.go`), the thresholds loader (`config.go`), and mechanism attribution (`attribution.go`).
- **Levers**: `internal/levers`, one file per lever, L1 to L12.
- **Sandbox**: `internal/sandbox`. Docker networks, labels, and the label-scoped reaper.
- **Orchestrator and store**: `internal/orch` (state machine, step IDs, lease) over `internal/store` (SQLite in WAL mode, pure Go).
- **Agents and LLM**: `internal/agents` (roles, prompts, schema and citation checks, budget, Fixer) and `internal/llm` (Ollama, cassette record and replay, disabled paid providers, redaction helpers).
- **Intake**: `internal/intake`, the deterministic ServiceMap extractor.
- **Web and API**: `web/` (React and TypeScript, canvas topology), built into `internal/api/dist` and embedded in the binary. `internal/api` serves REST, SSE, and the static build. `internal/replay` builds replay bundles from recorded runs.
- **CI gate and MCP**: `cmd/redline/check.go`, `cmd/redline/mcp.go`, `internal/mcp`.

Three packages are not on the `redline run` path today: `internal/search` (a standalone planner with a logistic refinement step and a generic bisection), `internal/fixer` (an older patch applier), and `internal/report` (an older headline generator). The engine uses its own search, fix, and headline code in `cmd/redline`, described below.

## The fleet

`cmd/redline/fleet.go` writes a compose override on top of the target's own `compose.yaml`. The entry service runs as the `replicas` count from `target.yaml` behind `rl-lb`, and dependencies run once each. With `--replicas 1` the compose topology runs as written, with no `rl-lb`. The engine's `rl-lb` defaults are `round_robin`, a per-try upstream timeout of half the SLO (at least 100 ms), one retry on the next upstream, active `/healthz` checks every 1000 ms with a 300 ms timeout, and no outlier ejection.

The compose project network is `internal: true` unless `target.yaml` sets `egress: true`. Only the `rl-lb` ingress publishes ports, and only on `127.0.0.1`. See `docs/SAFETY.md`.

The toxiproxy levers (L5 dependency latency, L6 dependency errors, L7 partition) are implemented in `internal/levers`, but the engine's fleet does not start a toxiproxy container today. Those levers are skipped with the reason "no toxiproxy in fleet" (`skipReason` in `cmd/redline/protocol.go`). The agents are told this in their fleet facts, so they should not propose triggers that cannot run.

## Experiment protocol

One experiment is one trial, run by `runTrial` in `cmd/redline/protocol.go`. Window lengths come from `phasePlan`.

1. **Fresh fleet.** Every trial starts with a restart of the whole compose project, so queues, caches, and stuck goroutines from one trial cannot leak into the next.
2. **Environment levers** (L3 CPU cores, L4 memory, L11 client retry, L12 LB policy) are applied before the warmup and reverted after the trial. G0 is measured with them already in place. The matching control trial (same environment, trigger off) is what isolates the trigger.
3. **Warmup**: 30 s at baseline load, discarded.
4. **Baseline window**: 30 s at baseline load. The judge computes G0 (median goodput fraction) and P0 (median p99).
5. **Trigger window**: T seconds, clamped to the range 5 to 120. Trigger levers (L2 capacity loss, L5 to L7 network faults, L8 cache flush, L9 restart wave, L10 mix shift) are applied at the window start and reverted at its end. A load surge (L1) switches the rl-load rate to surge times baseline.
6. **Recovery window**: W = max(60 s, 4T). Trigger levers are off and load is back at L. In the code, L is the baseline load: hypotheses express load as a surge inside the trigger window, so recovery returns to 1x.
7. **Hysteresis probe**, only when the service did not recover (G_rec below 0.5 x G0): a second rl-load run at 0.5 x L for 30 s, then back to L for 60 s.

The fast profile scales every duration by 0.4 (rounded, at least 1 s, and at least 3 s for the trigger window).

**Difference from the plan.** My plan had a separate 30 s "vulnerable window" between baseline and trigger where environment levers switched on. The code applies environment levers for the whole trial instead, so there is no vulnerable window (`VulnerableEnd` equals `BaselineEnd`).

## Verdicts

`Classify` in `internal/judge/judge.go` turns one trial's 1 s ticks into a verdict. Thresholds come from `configs/judge.yaml` at run time (`internal/judge/config.go`: unknown keys are an error, missing keys keep the defaults) and are stored with every verdict.

Current values in `configs/judge.yaml`:

| key | value | meaning |
|---|---|---|
| `stable_frac` | 0.9 | STABLE needs the minimum goodput in the trigger window at or above this fraction of G0 |
| `collapse_frac` | 0.5 | the collapse line, as a fraction of G0 |
| `collapse_win_s` | 5 | seconds below the collapse line needed to call a collapse |
| `recovery_frac` | 0.9 | recovered means G_rec at or above this fraction of G0 |
| `baseline_cv_max` | 0.05 | INCONCLUSIVE if the coefficient of variation of baseline goodput is above this |
| `generator_lag_max` | 0.02 | INCONCLUSIVE if more than this fraction of arrivals started late |
| `hysteresis_frac` | 0.9 | after the hysteresis probe, recovered means goodput at or above this fraction of G0 |

Definitions. G(t) is goodput as a fraction of offered requests in each second (a 2xx within the SLO). G_rec is the median G over the last 30 s of the recovery window (scaled on the fast profile). An arrival is late when it started more than one mean inter-arrival interval after its scheduled time. The lag gate uses the offered-weighted fraction of late arrivals over the whole run.

The judge checks, in this order:

1. **INCONCLUSIVE**: an empty baseline, baseline CV above 0.05, or generator lag above 0.02. It never counts as a finding and never refutes.
2. **CRASH_LOOP**: 3 or more entry-replica restarts during the trial (Docker's restart count, ignored when Redline itself restarted replicas with L9), or all upstreams down at the end of W. The engine does not report the "all upstreams down" input yet, so today this fires on restarts only.
3. **STABLE**: the minimum G over the trigger window is at least 0.9 x G0.
4. **METASTABLE_LOAD_RECOVERABLE**: G_rec below 0.5 x G0, and the median G over the last 60 s of the hysteresis probe at least 0.9 x G0.
5. **METASTABLE_STUCK**: G_rec below 0.5 x G0 and no recovery after the load drop.
6. **COLLAPSE_RECOVERED**: G below 0.5 x G0 for at least 5 s during the trigger window or the first 5 s of recovery, and G_rec at least 0.9 x G0.
7. **DEGRADED_PERSISTENT**: G_rec between 0.5 and 0.9 of G0. This class is my addition. It fills the gap between "recovered" and "metastable", and it is never a confirmation.
8. **DEGRADED_RECOVERED**: dipped below the stable line without a collapse, and G_rec at least 0.9 x G0.

A prediction of plain `METASTABLE` is accepted, but the judge always emits one of the two suffixed forms.

## Confirmation rule

`processCandidate` and `decideStatus` in `cmd/redline/teststage.go`.

- **Bad verdict match** (`isBadFor`). A METASTABLE prediction matches either METASTABLE class only. A COLLAPSE prediction matches COLLAPSE_RECOVERED or anything worse (METASTABLE, CRASH_LOOP). A CRASH_LOOP prediction matches CRASH_LOOP. COLLAPSE_RECOVERED never satisfies a METASTABLE prediction.
- **Own trigger**: up to 3 trials with seeds 11, 12, and 13, stopping early once 2 are bad or 2 bad can no longer be reached. INCONCLUSIVE trials count as runs but not as bad.
- **Escalation**, only if fewer than 2 were bad: one louder step (`escalate`). The surge goes up 1.25x (at least 1.25x, at most 4.0x), the duration 1.5x (at most 120 s), one more replica is lost or restarted when the fleet allows it, and dependency latency and error rates double. Up to 3 trials with seeds 21, 22, and 23, with the same early stop.
- **Controls**, only if a level reached 2 bad: up to 3 trials of the same environment with the trigger off, stopping at 2 STABLE or 2 not STABLE.
- **Status**:
  - CONFIRMED: 2 bad at the own trigger or at the escalation step, controls STABLE in 2, and at least one claimed mechanism signal seen (next section).
  - CONFIRMED_UNEXPLAINED: the same, but no claimed signal was seen. The benchmark counts this as found, with the mechanism wrong.
  - REFUTED: 0 bad at the own trigger and 0 bad at the escalation step.
  - UNRESOLVED: anything else, including running out of run budget.
  - INAPPLICABLE: the hypothesis has no trigger lever this fleet can actuate and no load surge.

**Difference from the plan.** Because of early stopping, REFUTED can rest on 0 of 2 at each level instead of 0 of 3. The counts are recorded in `test_outcomes.json`, so you can see exactly what ran.

TEST stops testing further candidates once one is CONFIRMED and records the rest as "not tested". The run budget defaults to 30 trials (`--budget-runs`). The BASELINE trial does not count against it.

## Mechanism attribution

`EvaluateSignals` in `internal/judge/attribution.go`. A hypothesis names signals from a fixed list. For a confirmed level, each claimed signal is evaluated on every bad trial at that level, and it counts as seen if it appears in any of them.

| signal | seen when |
|---|---|
| `retries_amplified` | client retries in flight peak above 2x the baseline median, or, from a zero baseline, at least max(3, 5% of offered RPS) |
| `cpu_saturated` | some container is at or above 95% of its CPU limit for at least 5 s during trigger or recovery |
| `dep_qps_spike_after_flush` | a non-entry container's CPU, used as a stand-in for dependency QPS because there is no toxiproxy, peaks above 3x its baseline median during the trigger or the 10 s after it |
| `queue_unbounded` | entry memory reaches 1.5x its baseline median by the end of recovery, or p50 in the last third of recovery is at least 3x baseline and 2x the first third |
| `pool_exhausted` | trigger p99 is at least 5x baseline p99 while the entry container's median CPU stays below 50% of its limit |
| `backlog_after_restart` | a restart lever fired and goodput fell below 0.5 x G0 |
| `gc_thrash` | entry memory at or above 90% of its limit while CPU is at or above 80% of its limit, for at least 3 s |
| `throughput_falls_with_cores`, `core_scaling_reverses` | one extra trial runs at a lower core count; seen if goodput at a lower core count beats the highest core count by more than 0.05 |
| `lb_sinkhole`, `wedged_replica_healthy` | need per-upstream data from rl-lb, which the engine does not collect yet, so they are never seen |

`internal/judge/signals.go` holds the signal names and an older `SignalsSeen` helper that the engine no longer calls.

## Search methods

All four methods share the protocol, the judge, the run budget, and the confirmation rule. The method is `--method` on `redline run`.

- **M0 random** (`--method random`, `runSearch` in `teststage.go`). Uniform random points in a 7-dimensional unit cube, mapped onto the fleet's lever space: load 1.0x to 3.0x, trigger duration 10 to 60 s, CPU cores from 1, 2, 4, and 8 limited to what the host has, client retries from 0, 1, 3, and 5 with no backoff, capacity loss up to replicas minus one, a restart wave in part of the cube, and a cache flush when the target declares one. Each point goes through the full confirmation rule in turn until one confirms or the budget ends.
- **M1 sweep** (`--method sweep`). A Latin hypercube of 6 screening trials (fewer on small budgets), one trial each, scored by badness (dip depth plus twice the recovery shortfall). Bad screens go through the full rule with the screen counted as the first repeat. Then up to 6 refinement rounds add two points each: one halfway from the worst point toward the harsh corner, and the midpoint of the two worst points.
  **Difference from the plan.** My plan called for a logistic classifier that samples where the predicted probability is near 0.5. The engine's sweep uses the badness-ordered midpoint rule above. The logistic version lives only in `internal/search`, which the engine does not call.
- **M2 single agent** (`--method single_agent`). One suspect role is chosen from the ServiceMap's most prominent knob kind (`suspectRoleFromServiceMap` in `run.go`) and called once.
  **Difference from the plan.** My plan described one call that plays every suspect class at once. The code picks one class.
- **M3 team** (`--method team`, the default). The seven suspect roles are called one after another.
- **Extractor baseline** (`--method extractor`). Hypotheses built only from the deterministic extractor's facts, never from the target name, README, or `truth.yaml` (`internal/agents/extractor_suspect.go`). It is a labeled baseline, not one of the four benchmark arms.

Search hypotheses carry no mechanism and claim no signals, so a confirmation from M0 or M1 is always CONFIRMED_UNEXPLAINED. They predict COLLAPSE, so any collapse or worse counts.

## Edge tracing

`stepTrace` and `edgeMap` in `cmd/redline/trace.go`. This runs only for a CONFIRMED or CONFIRMED_UNEXPLAINED finding.

1. Start at the confirming hypothesis (the escalated copy if it confirmed at escalation).
2. For each numeric trigger lever it sets (load surge, duration, capacity loss, restart wave), bisect between the harmless end and the confirming value with 3 probes, holding the others fixed. Then repeat the boundary point once. If that repeat is not bad, the confirming value is reported as the edge.
3. The redline tuple is the smallest bad value per lever plus the fixed environment (CPU cores, client retry max, cache flush). The safe neighbor is the largest harmless value seen.
4. The 2D edge map uses the two levers with the widest harmless margin. Each axis runs from the harmless end to 1.25x the confirming value, capped by the lever range. The grid is 5 by 5 on the standard profile and 3 by 3 on the fast profile, with one trial per cell and both values applied. Cells the deadline does not allow are written as UNMEASURED, never guessed. The frontier is the first bad column in each row.
5. The headline sentence is built from tuple numbers only (`headline` in `stages.go`).

**Difference from the plan.** My plan repeats the final boundary under the full 2 of 3 rule and fills a 5 by 5 map on the fast profile. The code repeats the boundary once and uses 3 by 3 on the fast profile.

## Fixer and the accept rule

`cmd/redline/fix.go` and `internal/agents/fixer_agent.go`.

1. The investigation already works on a private copy of the target in `runs/<id>/worktree` (a plain copy, not a git worktree). `truth.yaml` and calibration notes are never copied (`isAnswerKey` in `run.go`).
2. The Fixer agent sees the confirmed hypothesis and the full text of up to 3 files that its evidence cites. It returns exact find and replace edits (at most 4) instead of a diff, because small local models rarely write a diff that applies. Redline applies the edits and writes the unified diff it applied as `fix.patch`.
3. If the edits do not apply or the rebuild fails, the error goes back to the Fixer once. Two failed attempts mean the fix is recorded as failed.
4. On success the fleet is recreated from the patched images.

Verify (`verify` in `trace.go`):

- Rerun the confirming experiment up to 3 times. One bad repeat rejects the fix.
- Compare baseline windows: the median baseline goodput and p99 of the verify trials against the confirming trials before the fix. Goodput may not drop by more than 2%, and p99 may not rise by more than 10%.
- Re-trace the first traced lever (load, when the hypothesis surges load): probe one step past the confirming value, where a step is a quarter of the distance from the harmless end (at least 1 for integer levers). The edge moved if that probe is not bad.
- Accept only if all three hold. Otherwise the fix is rejected and `verify.json` says why. Redline never pushes a patch anywhere.

## Orchestrator durability

`internal/orch/orch.go`, `internal/store/store.go`, and `cmd/redline/resume.go`.

- An investigation is an explicit state machine: INTAKE, BUILD, FLEET_UP, BASELINE, MAP, SUSPECT, PLAN, TEST, TRACE, FIX, VERIFY, REPORT, then DONE or FAILED.
- Every step has a deterministic ID, `<inv>/<state>/<n>`. The event log in SQLite (WAL mode) records a start and a completion for each step. A step whose start was logged without a completion reruns in adopt mode, and an `OnAdopt` hook can clean up side effects tagged with that step ID.
- The running process holds a lease with a 15 s TTL, renewed every 5 s. A new process can take over only after the lease expires. A process that loses its lease stops writing.
- The engine also writes `runs/<id>/engine_state.json` after every step and every trial, atomically (temp file, then rename). `redline run <target> --resume <id>` reloads it and the trial timeseries in `runs/<id>/trials/`, takes the lease, and continues from the last completed step. TEST skips candidates that were already decided.
- Live Ollama calls are recorded into `runs/<id>/cassette.json`, keyed by a hash of the prompt, model, and parameters. In record mode a recorded entry is returned before any live call, so a resumed run gets the same agent outputs.

The durability study S5 (`results/S5.json`) exercises the orchestrator package with fake steps and in-process crashes. A SIGKILL test of a full `redline run` is still pending.

## Agent roles

`internal/agents/agents.go` and `internal/agents/prompts.go`.

| role | runs today | what it does |
|---|---|---|
| seven suspect hunters | yes: M3 calls all, M2 calls one | retry and timeout, cache stampede, pools and queues, lock and core scaling, memory and GC, LB failover, recovery; each returns one Hypothesis in the schema |
| Fixer | yes, after a confirmed finding | exact edits to the cited files |
| Cartographer | no | the prompt exists; MAP uses the deterministic extractor only |
| Planner (LLM ranking) | no | PLAN is deterministic: dedupe by class, first evidence line, trigger, and environment, then order by the hypothesis prior |
| Analyst, Reporter | no | an Analyst prompt exists; the report is a template and numbers come from code |

Every agent call goes through `Runner.Call`. It renders the prompt, refuses to send it if it contains a secret-like string, reserves budget, calls the model at temperature 0 with a fixed seed and Ollama's JSON-schema output mode, validates the output against the role's JSON Schema in `schemas/`, and then checks every evidence quote. A quote passes if it appears (ignoring case) within 3 lines of the cited line in the real file. Failing outputs are dropped and logged in `model_calls.json`. There is no fallback to the extractor. A hypothesis of class `other`, a predicted verdict of STABLE, or a prior below 0.1 counts as "the agent found nothing".

Suspect agents get the ServiceMap JSON, excerpts of up to 5 files that the ServiceMap cites (or the first 5 source files if it cites none), and fleet facts: replica count, baseline load, SLO, client retry policy, and which levers this fleet can actuate. The token budget defaults to 400000 per investigation (`--budget-tokens`). The model defaults to `qwen2.5:7b` on local Ollama.

Model output is clamped into lever ranges before use (`normalize` in `stages.go`). A load written as a percent is converted, load is capped at 4.0x, duration at 120 s, and CPU cores snap to 1, 2, 4, or 8.

## Prompt-injection hygiene

- Repository content is untrusted data. The prompts wrap it in a delimited block, and the system prompt tells the model to treat everything inside as data and ignore any instructions there (`internal/agents/prompts.go`). The block is currently labeled `TRUSTED-INPUT`, which reads backwards. The system prompt is what carries the rule.
- Agents get no tools: no shell, no network, no file writes. They return JSON only, and the engine decides what runs.
- Agents never see verdicts as facts and cannot confirm anything. Only the judge confirms.
- My plan also called for logging instruction-like repository text (for example "ignore previous instructions") as a security note in the report. That detector is not implemented yet.

## Integrity

`internal/integrity` fails the tests if any Go file under `cmd/` or `internal/` mentions a zoo target name or `truth.yaml` outside an allow-list of scoring-harness files. Hypotheses come only from agents, the search methods, or the extractor baseline.

## CI gate

`cmd/redline/check.go` reads `.redline/scenarios.yaml` (written by `redline run --export-scenarios`), reruns each repro once on the fast profile, and probes the edge with the probed lever 15% below the recorded redline. It fails closed: a missing or empty file, an INCONCLUSIVE rerun, a verdict worse than recorded, a collapse at the edge probe, or a scenario with no edge probe all fail. Only the load lever is supported for the edge probe. It prints a markdown summary for a PR comment and never posts it.
