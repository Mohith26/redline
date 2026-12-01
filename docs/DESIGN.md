<!-- inputs: judge.stable_frac=0.9, judge.collapse_frac=0.5, judge.collapse_win_s=5, judge.recovery_frac=0.9, judge.baseline_cv_max=0.05, judge.generator_lag_max=0.02, judge.hysteresis_frac=0.9 -->
<!-- inputs: warmup_s=30, baseline_s=30, vulnerable_s=30, trigger_min_s=5, trigger_max_s=120, recovery_min_s=60, recovery_mult=4, rec_tail_s=30, hyst_low_s=30, hyst_back_s=60, hyst_load=0.5, fast_scale=0.4, fast_window_s=12, early_rec_s=5, host_load_max=12, host_wait_max_s=1200, host_poll_s=10 -->
<!-- inputs: lease_ttl_s=15, renew_s=5, budget_runs=30, budget_tokens=400000, citation_window_lines=3, max_fix_files=3, max_fix_edits=4, edge_grid=5, load_max=4.0, esc_surge=1.25, esc_dur=1.5, lb_timeout_ms=5000, lb_health_ms=1000, lb_health_timeout_ms=300, goodput_reg=2%, p99_reg=10%, check_margin=15%, seeds_own=11, seeds_own_2=12, seeds_own_3=13, seeds_esc=21, seeds_esc_2=22, seeds_esc_3=23, gen_cpus=4, subnet_blocks=2048 -->
<!-- inputs: sweep_load_min=1.0, sweep_load_max=2.0, sweep_surge_min=1.2, sweep_dur_min=10, sweep_dur_max=60, sweep_dims=7, dep_lat_min=100, dep_lat_max=2000, dep_err_min=10%, dep_err_max=100%, cpu_sat_pct=95%, gc_cpu=80%, gc_mem=90%, pool_p99=5x, pool_cpu=50%, dep_spike=3x, dep_floor=0.5%, dep_tail_s=10, mem_growth=1.5x, lat_rise=3x, lat_rise_first=2x, retries_amp=2x, retries_floor=5%, lock_done=80%, sink_share=50%, sink_fair=2x, sink_min_req=10, sink_err=50%, gc_s=3, sink_s=3 -->

# Redline design

This is how Redline works on `main` for the `v0.1.0` MVP. Every rule names the file that implements it, so you can check me. Where the code differs from my original plan, I say so.

## Architecture

```
 target (dir, GitHub URL, image, compose file, or owned URL)
   -> INTAKE -> BUILD -> FLEET_UP -> BASELINE -> MAP -> SUSPECT -> PLAN -> TEST
                                                                           |
   REPORT <- VERIFY <- FIX <- TRACE <--------------------------------------+
     |
     +-> finding.json, scenarios for redline check, replay bundles, edge_map.json, verify.json
         -> web app (redline serve), CI gate (redline check), MCP server (redline mcp)
```

- **CLI and engine**: `cmd/redline`. `run.go` wires the state machine, `stages.go` holds BASELINE through REPORT, `protocol.go` runs one experiment, `teststage.go` applies the confirmation rule and the search methods, `trace.go` does TRACE and VERIFY, `fix.go` does FIX with `fixcheck.go` for the per-language patch check, `fleet.go` and `toxiproxy.go` build the fleet, `loadgen.go` runs the generator container, `imagecache.go` reuses images.
- **Load balancer**: `cmd/rl-lb`, a Go reverse proxy in a container. Policies `round_robin`, `least_conn`, `random`; optional passive ejection and active health checks; per-try upstream timeout; optional retry on the next upstream; a 502 on upstream failure; per-upstream counters at `/_lb/stats`; config replaced at run time (lever L12).
- **Traffic generator**: `cmd/rl-load`, open loop. Arrivals follow a Poisson schedule at the target rate and never wait for responses, so a slow service cannot slow the offered load down. It models client timeouts and retries, fills request templates from seeded generators, and writes a per-request record log and a per-second aggregate.
- **Judge**: `internal/judge` (`judge.go` classifier, `config.go` thresholds loader, `attribution.go` mechanism signals).
- **Levers**: `internal/levers`, L1 to L12.
- **Sandbox**: `internal/sandbox` (networks, labels, explicit subnets, the label-scoped reaper).
- **Orchestrator and store**: `internal/orch` over `internal/store` (SQLite in WAL mode, pure Go).
- **Agents and LLM**: `internal/agents` (roles, prompts, schema and citation checks, budget, Fixer, injection notes) and `internal/llm` (Ollama, cassettes, disabled paid providers, redaction).
- **Intake**: `internal/intake` (sources, private-file filter, deterministic ServiceMap extractor).
- **Web and API**: `web/` (React, TypeScript, canvas topology) built into `internal/api/dist` and embedded in the binary; `internal/api` serves REST, SSE, and the static build; `internal/replay` builds replay bundles.
- **CI gate and MCP**: `cmd/redline/check.go`, `cmd/redline/checkengine.go`, `cmd/redline/mcp.go`, `internal/mcp`.

`internal/search` holds the 2D edge-map grid helper the engine uses. `internal/report` holds an older headline generator that `redline run` no longer calls.

## The fleet

- **Replicas and rl-lb** (`cmd/redline/fleet.go`). Redline writes a compose override on top of the target's own `compose.yaml`. The entry service runs as the `replicas` count from `target.yaml` behind `rl-lb`; dependencies run once each. `rl-lb` defaults match the zoo validation harness: `least_conn`, a 5000 ms per-try upstream timeout (longer than every client timeout, so the balancer adds no retry layer on slow responses), one retry on the next upstream for transport errors, active `/healthz` checks every 1000 ms with a 300 ms timeout, no outlier ejection. `target.yaml` can override the policy and the upstream timeout. With `--replicas 1` the compose topology runs as written, with no `rl-lb`.
- **Toxiproxy on every dependency edge** (`cmd/redline/toxiproxy.go`). Each dependency moves to its own internal network, and one toxiproxy container joins every network with aliases for the dependencies. Every caller that dials `D:<port>` goes through toxiproxy without any change to the target. A dependency whose port cannot be found is left direct and reported, never guessed. The admin port binds to `127.0.0.1` only. Measured: `results/S_toxiproxy_edge.json`.
- **No egress, explicit subnets** (`internal/sandbox/subnets.go`). The project networks are internal unless `target.yaml` sets `egress: true` (measured in `results/S_sandbox_egress.json`). Redline networks get explicit /24 subnets from `10.231.0.0/13`, a range of 2048 blocks that Docker's default pools do not use, so investigations never exhaust the pools other projects rely on.
- **Generator in the fleet** (`cmd/redline/loadgen.go`). rl-load runs as a container on the fleet network (content-hashed image, 4 CPUs, GOMAXPROCS matched), so Docker Desktop's host port forwarder is not in the measured path. Its control port is published on `127.0.0.1`, and the trial clock starts when that control endpoint first answers. `REDLINE_GENERATOR=host` keeps the old host generator.
- **Image cache by content hash** (`cmd/redline/imagecache.go`). For each built service, Redline hashes the build context (paths, modes, contents, minus `.git`), the Dockerfile path, build args, and target stage, and tags the image `rl-img-<service>-<sha12>` with `redline.managed=true`. BUILD only builds tags that do not exist. A FIX changes the hash, so fixed code always gets a fresh image.
- **Out-of-memory kills** (`cmd/redline/oom.go`). An OOM kill of Redline's own infrastructure (rl-lb, ingress, toxiproxy) during a trial makes the trial INCONCLUSIVE. An OOM of a target service is a real failure mode and is kept as evidence.

## Experiment protocol

One experiment is one trial, run by `runTrial` in `cmd/redline/protocol.go`. Window lengths come from `phasePlan`.

0. **Host-load gate.** Before each trial, `waitHostLoad` waits until the host's 1-minute load average is below `REDLINE_MAX_HOST_LOAD` (default 12), checking every 10 s, for at most `REDLINE_MAX_LOAD_WAIT_S` (default 1200 s). The load at start and the wait are recorded on the trial. This exists because a busy laptop makes the generator fall behind, which the judge rightly calls INCONCLUSIVE.
1. **Fresh fleet.** Every trial restarts the whole compose project, so queues, caches, and stuck goroutines cannot leak between trials.
2. **Environment levers** (L3 CPU cores, L4 memory, L11 client retry, L12 LB policy) are applied before the warmup and reverted after the trial, so G0 is measured with them in place. The control trial (same environment, trigger off) isolates the trigger.
3. **Warmup**: 30 s at baseline load, discarded.
4. **Baseline window**: 30 s at baseline load. The judge computes G0 (median goodput fraction) and P0 (median p99).
5. **Vulnerable window**: 30 s with the load raised to the experiment load L, trigger still off.
6. **Trigger window**: T seconds, clamped to 5 to 120. Trigger levers (L2 capacity loss, L5 to L7 dependency faults through toxiproxy, L8 cache flush, L9 restart wave, L10 mix shift, L1 surge) are applied at the window start and reverted at its end.
7. **Recovery window**: W = max(60 s, 4T), trigger levers off, load held at L.
8. **Hysteresis probe**, only when the trial is conclusive and G_rec is below 0.5 x G0: a second rl-load run at 0.5 x baseline for 30 s, then back to L for 60 s. The trial is then classified again with the probe included.

**The experiment load L** (`experimentLoad`). If the trigger has at least one applicable lever other than load, L is the hypothesis's `trigger.load`, held from the vulnerable window through recovery, with no extra surge. That is the metastability question: does the service recover at the same load once the trigger is gone? If load is the only trigger lever, the trigger is a surge of `trigger.load` over L = 1, and recovery returns to baseline load. The control trial uses the same L and environment with trigger levers off.

**Fast profile.** Warmup, baseline, vulnerable, recovery, and hysteresis windows scale by 0.4 (so 12 s instead of 30 s). The trigger duration T is not scaled: it is a lever value, and a tuple that says 20 s means 20 s were applied.

## Verdicts

`Classify` in `internal/judge/judge.go` turns one trial's 1 s ticks into a verdict. Thresholds come from `configs/judge.yaml` (`internal/judge/config.go`: unknown keys are an error) and are stored with every verdict.

| key | value | meaning |
|---|---|---|
| `stable_frac` | 0.9 | STABLE needs the minimum goodput in the trigger window at or above this fraction of G0 |
| `collapse_frac` | 0.5 | the collapse line as a fraction of G0; also the floor G_rec must clear for STABLE |
| `collapse_win_s` | 5 | seconds below the collapse line (trigger window plus the first 5 s of recovery) to call a collapse |
| `recovery_frac` | 0.9 | recovered means G_rec at or above this fraction of G0 |
| `baseline_cv_max` | 0.05 | INCONCLUSIVE if the coefficient of variation of baseline goodput is above this |
| `generator_lag_max` | 0.02 | INCONCLUSIVE if more than this fraction of arrivals started late |
| `hysteresis_frac` | 0.9 | after the hysteresis probe, recovered means goodput at or above this fraction of G0 |

G(t) is goodput (2xx within the SLO) as a fraction of offered requests each second. G_rec is the median G over the last 30 s of the recovery window (12 s on the fast profile). The lag gate uses the offered-weighted mean of per-tick lag fractions, which is the fraction of all arrivals in the run that started late; the worst single tick is recorded but not gated.

The judge checks, in this order:

1. **INCONCLUSIVE**: an empty baseline, baseline CV above 0.05, or generator lag above 0.02. It never counts as a finding and never refutes. The trial's other metrics are not computed.
2. **CRASH_LOOP**: 3 or more entry-replica restarts during the trial that Redline did not cause, or all entry upstreams down at the end of W (`allEntryDown`).
3. **STABLE**: the minimum G over the trigger window is at least 0.9 x G0 **and** G_rec is at least 0.5 x G0.
4. **METASTABLE_LOAD_RECOVERABLE**: G_rec below 0.5 x G0, and the median G over the last 60 s of the hysteresis probe at least 0.9 x G0.
5. **METASTABLE_STUCK**: G_rec below 0.5 x G0 and no recovery after the load drop.
6. **COLLAPSE_RECOVERED**: G below 0.5 x G0 for at least 5 s during the trigger or the first 5 s of recovery, and G_rec at least 0.9 x G0.
7. **DEGRADED_PERSISTENT**: G_rec between 0.5 and 0.9 of G0. My addition; it is never a confirmation.
8. **DEGRADED_RECOVERED**: dipped below the stable line without a collapse and recovered.

**The STABLE clarification.** My spec defined STABLE by the trigger window alone. A real `timeoutcascade` trace trial held full goodput during the trigger and then collapsed afterwards, still at 0 at the end of W, and the spec's wording called it STABLE. The judge now also requires G_rec at or above `collapse_frac` x G0 for STABLE (the comment on `stable_frac` in `configs/judge.yaml` says so). This is stricter than the spec, never looser, and it applies to control trials too, which makes confirmation harder.

A prediction of plain `METASTABLE` is accepted, but the judge always emits one of the two suffixed forms.

## Confirmation rule (Section 8.3)

`processCandidate`, `repeatLevel`, and `decideStatus` in `cmd/redline/teststage.go`.

- **Bad verdict match** (`isBadFor`). A METASTABLE prediction matches either METASTABLE class only. A COLLAPSE prediction matches COLLAPSE_RECOVERED or anything worse. A CRASH_LOOP prediction matches CRASH_LOOP. COLLAPSE_RECOVERED never satisfies a METASTABLE prediction.
- **Own trigger**: up to 3 conclusive trials with seeds 11, 12, 13. It stops early at 2 bad, or when 2 bad can no longer be reached after a bad one. With 0 bad it runs all 3, because REFUTED needs 0 of 3. An INCONCLUSIVE trial counts for nothing and is replaced by one more seed (at most 2 extras).
- **Escalation**, only if fewer than 2 were bad: one louder step (`escalate`). The surge goes up 1.25x (at least 1.25x, at most 4.0x), the duration 1.5x (at most 120 s), one more replica is lost or restarted when the fleet allows it, and dependency latency and error rates double. Seeds 21, 22, 23, same rules.
- **Controls**, only if a level reached 2 bad: same environment and L, trigger off, until 2 STABLE or 2 not STABLE out of at most 3 conclusive; INCONCLUSIVE controls are replaced the same way.
- **Status**:
  - CONFIRMED: 2 bad at the own trigger or at escalation, controls STABLE in 2, and at least one claimed mechanism signal seen.
  - CONFIRMED_UNEXPLAINED: the same, with no claimed signal seen. The benchmark counts this as found, mechanism wrong.
  - REFUTED: 0 bad in 3 conclusive trials at the own trigger **and** 0 bad in 3 at escalation.
  - UNRESOLVED: anything else, including running out of run budget.
  - INAPPLICABLE: no trigger lever this fleet can actuate and no load surge.

**Run budget.** Default 30 trials (`--budget-runs`, or `--budget runs=N,tokens=M`). INCONCLUSIVE trials do not consume it; they are recorded and counted separately. TEST stops after the first CONFIRMED candidate and records the rest as not tested.

## Mechanism attribution (Section 8.4)

`EvaluateSignals` in `internal/judge/attribution.go`. Signal names are fixed in `internal/judge/signals.go`. For the confirming level, each claimed signal is evaluated on every bad trial and counts if it appears in any of them.

| signal | seen when |
|---|---|
| `retries_amplified` | client retries in flight peak above 2x the baseline median, or, from a zero baseline, at least max(3, 5% of offered RPS) |
| `cpu_saturated` | some container is at or above 95% of its CPU limit for at least 5 s during trigger or recovery |
| `dep_qps_spike_after_flush` | a non-entry container's CPU (a stand-in for dependency QPS) peaks above 3x its baseline median (floor 0.5%) during the trigger or the 10 s after it |
| `queue_unbounded` | memory of the entry or of a dependency reaches 1.5x its baseline median by the end of recovery, or p50 in the last third of recovery is at least 3x baseline and 2x the first third |
| `pool_exhausted` | trigger p99 is at least 5x baseline p99 while the entry container's median CPU stays below 50% of its limit |
| `lock_wait` | during trigger and recovery the fleet completes at most 80% of the offered load and p99 is at least 5x baseline while the entry tier's median CPU stays below 50% of its limit (a throughput ceiling that is not CPU) |
| `backlog_after_restart` | a restart lever fired and goodput fell below 0.5 x G0 after it |
| `gc_thrash` | entry memory at or above 90% of its limit while CPU is at or above 80% of its limit, for at least 3 s |
| `throughput_falls_with_cores`, `core_scaling_reverses` | one extra trial runs at a lower core count (`coresComparison`); seen if goodput at a lower count beats the highest count |
| `lb_sinkhole` | from rl-lb per-upstream counters: for at least 3 s, one upstream draws at least 50% of requests and 2x its fair share, with at least 10 requests that second, and answers at least 50% of them with errors |
| `wedged_replica_healthy` | needs a per-replica health probe; never reported seen in this version |

`pool_exhausted` and `lock_wait` describe the same measurable shape, so either name is accepted for either mechanism. Search hypotheses claim no signals, so a confirmation from random or sweep is always CONFIRMED_UNEXPLAINED.

## Suspects and search

All methods share the protocol, the judge, the run budget, and the confirmation rule (`--method`).

- **M3 team** (`--method team`, the default). A Cartographer call adds knobs the extractor missed (only knobs whose name appears at the cited line), then seven suspect roles run (retry and timeout, cache stampede, pools and queues, lock and core scaling, memory and GC, LB failover, recovery), then a Planner call ranks the deduplicated candidates (`agentSuspectPhase` in `stages.go`). The deterministic Planner fills only lever settings a hypothesis left unset and records each addition in `planner_added`.
- **M2 single agent** (`--method single_agent`). One call plays all suspect classes.
- **M1 sweep** (`--method sweep`). A stratified Latin hypercube over 7 dimensions (load, duration, cores, client retries, intensity, LB policy, dependency fault size), families taken round-robin (load surge, capacity hang, capacity crash, restart wave, cache flush, dependency latency, errors, partition, as the fleet allows). Load is sampled from 1.0x to 2.0x (a surge at least 1.2x), duration from 10 to 60 s. Then active refinement: a logistic model of badness over the screened points picks the point with predicted probability closest to 0.5, alternating with one step harsher than the worst point in its family. Bad screens go through the full rule with the screen as the first repeat, mildest load first, skipping points whose goodput already sagged in the vulnerable window (their control could never be STABLE).
- **M0 random** (`--method random`). Uniform random family and point, each through the full rule.
- **Extractor baseline** (`--method extractor`). Hypotheses from the deterministic extractor's facts only (`internal/agents/extractor_suspect.go`). A labeled baseline, not a benchmark arm.

**Recorded hypotheses.** With `REDLINE_HYPOTHESES_CACHE=<dir>`, suspect output is cached by a key over the agent-visible source tree plus `target.yaml`, the method, the model, the code-access mode, and the prompt version (`suspectCacheKey`). `cassettes/hypotheses/` holds real `qwen2.5:7b` output for `mailgate`, `sinkhole`, `timeoutcascade`, and `retrystorm` (team and single agent). Runs that use it label the candidates as recorded output with the model and time.

## Agents and their limits

`internal/agents/agents.go`, `team_roles.go`, `prompts.go`, `fixer_agent.go`.

- Every call is schema-constrained (Ollama JSON-schema mode, temperature 0, fixed seed) and validated against `schemas/`. Suspect evidence quotes must appear within 3 lines of the cited line; multi-line and elided quotes are checked line by line, and a blank line never satisfies a quote. A wrong line number is repaired only when a long quote matches exactly one line of the cited file. Failing outputs are dropped and logged in `model_calls.json`; there is no fallback.
- Repository text sits inside an untrusted-data block and the system prompt says to ignore instructions inside it. Instruction-like lines in the target ("ignore previous instructions") are logged as security notes (`injection.go`). Agents get no tools.
- A prompt that contains a high-confidence secret is refused; other secret-like values are redacted first. The Fixer runs the same check and refuses edits that introduce secrets. Cassette writes redact prompts and responses (`internal/llm/cassette.go`).
- The Analyst and Reporter write prose after a confirmation, and may not introduce numbers that are not in their inputs (`NewNumbers`).
- Token budget defaults to 400000 per investigation. The model defaults to `qwen2.5:7b` on local Ollama. `REDLINE_POST_MODEL` (and the `REDLINE_MODEL_WINDOWS` fallback) can pick a different local model for Analyst, Reporter, and Fixer.

## Edge tracing

`stepTrace` and `edgeMap` in `cmd/redline/trace.go`, only for CONFIRMED or CONFIRMED_UNEXPLAINED.

1. Start at the confirming hypothesis (the escalated copy if it confirmed at escalation).
2. For each numeric trigger lever it sets (load, duration, capacity loss, restart wave), bisect toward the harmless end with 3 probes, others fixed, then repeat the boundary once. If the repeat is not bad, the confirming value is the edge.
3. The redline tuple is the smallest bad value per lever plus the fixed environment; the safe neighbor is the largest harmless value seen.
4. The 2D edge map uses the two levers with the widest harmless margin, from the harmless end to one escalation step past the confirming value. The grid is 5 by 5 by default (`REDLINE_EDGEMAP_STEPS` shrinks it only for time, and the file records it). Each cell is one trial with both values applied; cells the deadline did not allow are UNMEASURED, never guessed.
5. The headline sentence is built from tuple numbers only.

**Difference from the plan.** My plan repeats the final boundary under the full 2 of 3 rule. The code repeats it once.

## Fixer and the accept rule (Section 13)

<!-- inputs: fix_attempts=3, startup_wait_s=90, verify_repeats=3, retrace_steps=2, trace_step_div=4 -->

`cmd/redline/fix.go` (FIX), `cmd/redline/fixcheck.go` (the language check), `internal/agents/fixer_agent.go` (prompt, schema, edit application), `cmd/redline/trace.go` (`verify`), `internal/fixer/fixer.go` (`Decide`).

1. The investigation already works on a private copy in `runs/<id>/worktree` (a plain copy, not a git worktree). A redo of FIX first restores any file an earlier FIX patched (originals are kept in `runs/<id>/fix.orig`) and deletes stale `fix.patch` and `fix.attempt-*.patch` files, so every FIX starts from the unfixed code.
2. The Fixer sees the confirmed hypothesis and the full, line-numbered text of up to 3 files its evidence cites, and returns at most 4 edits. The preferred edit names a line range and gives the new text for it (small local models rarely copy a block verbatim, and a find text with `...` elision never matches); exact find and replace edits are still accepted. Overlapping ranges are an error. If a range edit repeats the line just outside its range as its first or last line, the duplicate is dropped. Edits that introduce a secret are refused.
3. **Validate and retry, up to 3 attempts** (`fixMaxAttempts`). An attempt fails, and its error text goes back to the Fixer for the next attempt, when:
   - the output is not valid JSON for the schema, or an edit does not apply;
   - the edits change nothing, or change only whitespace and indentation (`whitespaceOnly`);
   - the language check fails. Each changed file is checked inside a throwaway container built from the image the target's own Dockerfile uses, with no network: `node --check` for JavaScript, `python -m py_compile` for Python, `go vet ./...` in the file's module for Go. The exact checker output plus the patched lines around the error go back. If no suitable image is present locally the check is skipped and recorded as skipped; checks never pull;
   - the rebuild fails (the build log tail goes back);
   - the recreated fleet does not come up, or the entry does not answer HTTP within 90 s (container status and a log tail go back). This catches patches that pass the syntax check but break startup, such as a module that returns before it listens.

   Every failed attempt restores the original files. Each attempt's diff is kept as `fix.attempt-<n>.patch`, and the applied one as `fix.patch`. After 3 failures FIX is recorded failed and the fleet is rebuilt on the unfixed code.
4. **VERIFY** (`verify` in `trace.go`). Rerun the confirming experiment up to 3 times on the fixed build (seeds 201 to 203):
   - **Any failure class rejects.** A repeat that is COLLAPSE_RECOVERED, CRASH_LOOP, or either METASTABLE class counts as bad whatever the hypothesis predicted (`verifyBad`), and one bad repeat stops VERIFY with a rejection.
   - **INCONCLUSIVE never passes.** An INCONCLUSIVE repeat stops VERIFY and the fix is not accepted, because the measurement cannot be trusted.
   - Compare baseline windows: the median baseline goodput and p99 of the verify repeats against the confirming trials. Goodput may not drop by more than 2% and p99 may not rise by more than 10%; improvements never count against a fix.
   - Re-trace the most sensitive traced lever on the fixed build, up to 2 steps past the confirming value (one step is a quarter of the distance from the harmless end to the confirming value). The fixed service must stay non-bad at least one step past the old edge.
   - `fixer.Decide` accepts only if all of these hold and all 3 repeats ran. Redline never pushes a patch anywhere.
5. The Fixer, Analyst, and Reporter may use a different local model from the suspects (`REDLINE_POST_MODEL`, with time windows in `REDLINE_MODEL_WINDOWS` and a fallback in `REDLINE_POST_FALLBACK`). For the agent methods, the first Fixer proposal is made right after TEST (`proposeEarly`, with its own apply and language-check retries) so it lands inside a model window; FIX still applies, checks, builds, and probes it before anything is deployed.

**What the accept rule does not prove.** VERIFY measures whether the bad verdict is gone without regressing the baseline. It does not check that the patch addresses the cited mechanism. On `timeoutcascade` an accepted patch removes the service's concurrency cap, which passes the rule but is not a fix I would ship (`results/S_engine_detection.json`). A semantic check of the patch against the hypothesis is future work.

**History.** Before commit `a21e143`, VERIFY counted only the predicted class as bad, so a CRASH_LOOP repeat did not reject a fix for a METASTABLE prediction, and a whitespace-only `mailgate` patch was accepted. The false accept is kept as evidence in `results/demo_runs/mailgate/team/`.

## Answer-key hygiene and integrity

- `internal/intake/private.go`: `truth.yaml`, `truth.yml`, `CALIBRATION.md`, the reference `fix.patch`, and anything listed in a target's `.redline-private` never enter the worktree, never feed the extractor, and are never shown to an agent.
- `internal/integrity` fails the tests if any Go file under `cmd/` or `internal/` mentions a zoo target name or `truth.yaml` outside an allow-list of scoring-harness files. Hypotheses come only from agents, the search methods, or the extractor baseline.

## Orchestrator durability

`internal/orch/orch.go`, `internal/store/store.go`, `cmd/redline/resume.go`.

- An investigation is an explicit state machine: INTAKE, BUILD, FLEET_UP, BASELINE, MAP, SUSPECT, PLAN, TEST, TRACE, FIX, VERIFY, REPORT, then DONE or FAILED. Each step has a deterministic ID; the SQLite event log records start and completion, and a step started without completion reruns in adopt mode.
- One process holds a lease (TTL 15 s, renewed every 5 s); a process that loses its lease stops writing.
- `runs/<id>/engine_state.json` is written atomically after every step and trial. `redline run <target> --resume <id>` continues from the last completed step; `--redo-from TRACE|FIX|VERIFY|REPORT` reruns from a later state. Live model calls are recorded in `runs/<id>/cassette.json`, so a resumed run gets the same answers.

`results/S5.json` covers the orchestrator package with fake steps and in-process crashes. A SIGKILL test of a full `redline run` has no committed result yet.

## CI gate (Section 18.1)

`cmd/redline/check.go` and `checkengine.go`. `redline check` reads `.redline/scenarios.yaml` (written by `redline run --export-scenarios`). A scenario that carries a hypothesis runs through the same trial engine as `redline run`: one fast-profile repro at the recorded trigger, and one edge probe with the recorded edge lever 15% below the recorded redline. It fails closed: a missing or empty file, a repro verdict worse than recorded, an INCONCLUSIVE rerun, a collapse at the edge probe, or a scenario with no edge probe all fail. The three METASTABLE classes share one rank, so run-to-run noise between them is not a regression. `--update` records the current repro verdicts after an intentional fix. It prints a markdown summary and never posts it.
