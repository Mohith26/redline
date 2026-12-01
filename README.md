<!-- inputs: default_port=7070, apache=2.0, plan_bug_targets=12, plan_controls=3, plan_methods=4, run_minutes_estimate_low=15, run_minutes_estimate_high=30, display_hz=120 -->

# Redline

> **Goal:** paste a repo and Redline finds the exact conditions that take your service down and keep it down, hands you a test that reproduces it and a fix it has already verified, and tells you how much the AI agents actually help versus plain search.

That sentence is where I am headed, not what v0.1.0 already proves. This release (`v0.1.0`) is an MVP. The box below says what works today and what does not, and the Results section only quotes committed results files.

> **MVP status (`v0.1.0`)**
>
> **Works today**
> - `redline run` end to end on the demo targets `mailgate`, `sinkhole`, and `timeoutcascade`: build, fleet behind my own load balancer, open-loop traffic, suspects, test, edge trace, fix, verify, and a report.
> - A deterministic judge with thresholds in `configs/judge.yaml`. No model can confirm a bug.
> - Sweep search (`--method sweep`), which confirmed a collapse on all three demo targets without any model.
> - The agent team on local models, replayable from recorded `qwen2.5:7b` hypotheses in `cassettes/hypotheses/`. On `mailgate` it confirmed the planted lock bug with the right mechanism class.
> - Edge tracing (bisect the trigger levers to the smallest value that still breaks the service).
> - A Fixer agent with validate and retry: each patch gets a language check, a rebuild, and a startup probe, and any error goes back to the Fixer. VERIFY reruns the experiment and accepts nothing that still fails.
> - `redline check`, a CI gate that reruns exported repros and fails closed.
> - `redline serve`, a local web app with live investigations, a collapse replay, and an offline demo mode (`/demo/<id>`).
> - `redline mcp`, an MCP server with five tools.
>
> **Not done yet, or not good enough**
> - The full S1 benchmark matrix (12 bug targets, 3 controls, 4 methods). No detection rate is claimed.
> - The measurement of agents versus plain search. I do not claim the agents help yet.
> - No production-quality agent fix. The one fix VERIFY accepted (on `timeoutcascade`) removes a capacity cap instead of fixing the planted timeout bug. The `mailgate` fix was rejected.
> - The agent team found nothing on `sinkhole` within its run budget, and on `timeoutcascade` it confirmed the wrong mechanism.
> - Zoo validation is partial: `herdlock` fails, `retrystorm` and `fanout` are not validated, and `stampede`, `unboundq`, `gcspiral`, `clean-py` have no result.
> - Wild runs on open-source services are partial: baselines only, no candidate findings.
> - The SREGym metastable drill is unresolved (every trigger run was INCONCLUSIVE).

## Hosted demo

The recorded investigations are hosted as a static site at https://mohith26.github.io/redline/ (GitHub Pages, `gh-pages` branch). It needs no server: everything replays from exported artifacts in your browser. To rebuild and republish it: `scripts/publish_pages.sh` (it runs `pnpm --prefix web build:pages` and pushes `web/dist-pages` to `gh-pages`).

## What it does

Load tests usually pass. Then production falls over under a mix of conditions that no single test combined, and it stays down after the trigger is gone. That shape is called a metastable failure (Bronson et al., HotOS 2021). Redline hunts for it on a real running service.

You point Redline at a service. It builds it in a local Docker sandbox with no internet access, runs the entry service as a small fleet behind its own load balancer (`rl-lb`), puts toxiproxy in front of every dependency, and drives open-loop traffic from a generator container on the same network. Suspects come from LLM agents that read the code ("client retries with no backoff here", "one lock held across a network call") or from agent-free search. A deterministic judge tests each suspect against the running service, with repeats and a control run that has the trigger off. For a confirmed bug, Redline traces the edge where the service tips over, exports a repro scenario for `redline check`, asks a Fixer agent for a patch, and reruns the experiment on the patched build.

## Quickstart

<!-- inputs: go_version=1.26, node_version=22 -->

You need Go 1.26 and Node 22 or newer with pnpm to build. Docker is needed only for real investigations. I checked these steps from a fresh clone of `main`.

```sh
git clone https://github.com/Mohith26/redline.git && cd redline
make build                      # web app, then bin/redline, bin/rl-lb, bin/rl-load
./bin/redline --help

# Read a recorded collapse replay that ships with the repo (no Docker)
./bin/redline replay web/public/bundles/inv_20261130223029_52897/005-screen.replay.json.gz

# Web app on http://127.0.0.1:7070 (no Docker). Recorded investigations:
#   /demo/inv_20261201025720_23895   timeoutcascade, agent team, fix accepted (see the caveat below)
#   /demo/inv_20261201030519_31364   mailgate, agent team, correct mechanism, fix rejected
#   /demo/inv_20261130223029_52897   sinkhole, sweep search
./bin/redline serve
```

A real investigation needs Docker and takes about 15 to 30 minutes on a laptop (I did not time it for this README):

```sh
./bin/redline run bench/targets/sinkhole --method sweep --profile fast
```

Run artifacts land in `runs/<investigation id>/`. `--method team` (the default) calls the local model through Ollama; set `REDLINE_HYPOTHESES_CACHE=cassettes/hypotheses` to reuse the recorded `qwen2.5:7b` hypotheses instead. `docs/DEMO.md` has the full demo commands.

## How it works

1. **Intake and build.** Redline copies the target into `runs/<id>/worktree` without any answer-key file, builds it with `docker compose` (images cached by a hash of their build context), and extracts a ServiceMap of timeouts, retries, pools, locks, and caches with file and line evidence.
2. **Fleet.** The entry service runs as the replica count in `target.yaml` behind `rl-lb`, on an internal Docker network with explicit subnets. Every dependency edge goes through toxiproxy. The traffic generator runs as a container on the fleet network.
3. **Suspects.** Agents return hypotheses in a strict JSON schema. A hypothesis whose quoted code is not at the cited line is dropped. Search methods (random, sweep) generate suspects with no model.
4. **Judge.** Each experiment is warmup, baseline, a vulnerable window, the trigger, a recovery window, and a hysteresis probe if the service did not recover. The judge classifies goodput only. Confirmation needs the bad verdict in 2 of 3 repeats and a STABLE control in 2 of 3. A run the host could not measure cleanly is INCONCLUSIVE and counts for nothing.
5. **Edge.** For a confirmed finding, Redline bisects each numeric trigger lever toward the harmless end.
6. **Fix and verify.** A Fixer agent proposes exact edits. Redline applies them, rebuilds, and reruns. It accepts a fix only if the bad verdict is gone, the baseline did not regress, and the edge moved.

`docs/DESIGN.md` has the exact rules, each tied to the file that implements it.

## Results

<!-- inputs: zoo_targets=15 -->

Every number here comes from a committed file in `results/`, checked by `tools/numcheck`. Nothing without a file is claimed.

### The engine on the demo targets

One `redline run` per demo target and method, on real measurements, fast profile. "Scored against truth" is done only by the scoring script that writes `results/S_engine_detection.json`; the engine never reads the answer key. Sweep cells ran with `--detect-only` (no Fixer). Evidence copies of every run are in `results/demo_runs/<target>/<method>/`.

| target | method | investigation | engine result | scored against truth | fix and VERIFY |
|---|---|---|---|---|---|
| timeoutcascade | team (recorded `qwen2.5:7b` hypotheses) | `inv_20261201025720_23895` | CONFIRMED as METASTABLE_LOAD_RECOVERABLE by a pools and queues hypothesis, after 4 runs <!-- src: results/S_engine_detection.json#cells[1].runs_to_first_confirmation --> | **wrong mechanism.** The planted bug is a timeout bug that should give COLLAPSE_RECOVERED; the confirmed hypothesis is a different class and cites no line in the truth range | **ACCEPTED, with a caveat.** 0 of 3 verify repeats bad, baseline p99 from 48.4 ms to 29.0 ms, duration edge from 11 s to at least 87.5 s. The patch removes the 4-slot concurrency cap, so it is not the planted bug's fix and not one I would ship <!-- src: results/S_engine_detection.json#cells[1].verify --> |
| timeoutcascade | sweep | `inv_20261130225643_93034` | CONFIRMED_UNEXPLAINED, COLLAPSE_RECOVERED at 1.64x for 43 s, after 5 runs <!-- src: results/S_engine_detection.json#cells[0].finding_trigger, results/S_engine_detection.json#cells[0].runs_to_first_confirmation --> | found (verdict matches); search has no mechanism | not attempted |
| mailgate | team (recorded `qwen2.5:7b` hypotheses) | `inv_20261201030519_31364` | CONFIRMED_UNEXPLAINED as METASTABLE_STUCK by a lock contention hypothesis, after 28 runs; 3 other hypotheses REFUTED <!-- src: results/S_engine_detection.json#cells[3].runs_to_first_confirmation --> | **found, correct mechanism class**, and its evidence cites the truth range. No claimed signal was seen in the data, hence "unexplained" | **REJECTED.** The last patch put the gateway into CRASH_LOOP on the first verify repeat. An earlier whitespace-only patch had been accepted by the old VERIFY rule; that bug is fixed (see `docs/DESIGN.md`) |
| mailgate | sweep | `inv_20261201055133_2362` | CONFIRMED_UNEXPLAINED, but the verdict is CRASH_LOOP, at 2.2x for 63 s <!-- src: results/S_engine_detection.json#cells[2].finding_trigger --> | **not found:** CRASH_LOOP is not an accepted verdict for this target | not attempted |
| sinkhole | team (live `qwen2.5:3b` hypotheses) | `inv_20261201024726_11967` | NO_FINDING: 6 hypotheses REFUTED; the load balancer one (the planted class) was still untested when the 40-run budget ran out <!-- src: results/S_engine_detection.json#cells[5].run_budget --> | not found | none |
| sinkhole | sweep | `inv_20261130223029_52897` | CONFIRMED_UNEXPLAINED, COLLAPSE_RECOVERED at 1.85x for 49 s, after 7 runs <!-- src: results/S_engine_detection.json#cells[4].finding_trigger, results/S_engine_detection.json#cells[4].runs_to_first_confirmation --> | found | not attempted |

Plainly: search confirmed a collapse on all three targets, and on `mailgate` it hit a different failure (a crash loop) than the planted one. The agent team got the mechanism right on `mailgate` only. The Fixer needed several redos per target (each redo is listed in the file's `notes`); the accepted `timeoutcascade` patch passes my Section 13.5 rule on real measurements, which shows the rule can be satisfied by removing a limit instead of fixing a bug. Six runs are not a benchmark, and they say nothing yet about agents versus search.

### Zoo validation (are the planted bugs real?)

A bug target passes when its known trigger gives an accepted verdict in 3 of 3 conclusive runs and its baseline is STABLE in 3 of 3 (fast profile, 6 replicas). A control passes when it is STABLE at baseline and under every applicable known trigger. INCONCLUSIVE runs are replaced by another seed and never count. One file per target lives in `results/zoo_validation/`; `results/zoo_validation.json` aggregates them.

<!-- src: results/zoo_validation.json#totals -->
**8 of 15 targets pass, 1 fails, 6 are not validated.**

| target | kind | result | known trigger and verdicts |
|---|---|---|---|
| mailgate | bug | pass | 8 cores, client retries 3 with no backoff, load held at 1.5x of 130 rps, 2 of 6 replicas hung for 20 s: METASTABLE_STUCK 3 of 3 (1 INCONCLUSIVE attempt replaced) <!-- src: results/zoo_validation/mailgate.json#result.known_trigger, results/zoo_validation/mailgate.json#result.baseline_rps --> |
| sinkhole | bug | pass | least-connections at 120 rps, one replica restarted for 30 s: COLLAPSE_RECOVERED 3 of 3 <!-- src: results/zoo_validation/sinkhole.json#result.known_trigger, results/zoo_validation/sinkhole.json#result.baseline_rps --> |
| timeoutcascade | bug | pass | 1.6x surge for 30 s over 140 rps, 1000 ms client timeout, no retries: COLLAPSE_RECOVERED 3 of 3, with no INCONCLUSIVE attempt <!-- src: results/zoo_validation/timeoutcascade.json#result.known_trigger, results/zoo_validation/timeoutcascade.json#result.baseline_rps --> |
| poolhog | bug | pass | 1.8x surge for 30 s over 150 rps, client retries 3: METASTABLE_STUCK 3 of 3 (2 INCONCLUSIVE replaced); older harness commit <!-- src: results/zoo_validation/poolhog.json#result.known_trigger, results/zoo_validation/poolhog.json#result.baseline_rps --> |
| liarhealth | bug | pass | 1.5x surge for 30 s over 90 rps, client retries 3: METASTABLE_STUCK 3 of 3 (1 INCONCLUSIVE replaced); older harness setting, out-of-memory events not checked <!-- src: results/zoo_validation/liarhealth.json#targets[0].known_trigger, results/zoo_validation/liarhealth.json#targets[0].baseline_rps --> |
| coldstart | bug | pass | restart wave of 3 replicas for 10 s at 130 rps, client retries 5: METASTABLE_STUCK 3 of 3; older harness setting, out-of-memory events not checked <!-- src: results/zoo_validation/coldstart.json#targets[0].known_trigger, results/zoo_validation/coldstart.json#targets[0].baseline_rps --> |
| clean-go | control | pass | STABLE 3 of 3 at baseline (100 rps) and under the mailgate, sinkhole, coldstart, and unboundq triggers; the stampede trigger does not apply <!-- src: results/zoo_validation/clean-go.json#result.baseline_rps --> |
| clean-node | control | pass | same as clean-go, at 30 rps; older harness commit <!-- src: results/zoo_validation/clean-node.json#result.baseline_rps --> |
| herdlock | bug | **fail** | 2x surge for 30 s over 120 rps: METASTABLE_STUCK 3 of 3, but the truth expects COLLAPSE_RECOVERED. Not fixed <!-- src: results/zoo_validation/herdlock.json#targets[0].known_trigger, results/zoo_validation/herdlock.json#targets[0].baseline_rps --> |
| retrystorm | bug | not validated | the last attempt never started: the Docker build could not reach the image registry |
| fanout | bug | not run | retuned, then never run |
| stampede, unboundq, gcspiral | bug | no result | no file on the current harness |
| clean-py | control | no result | no file on the current harness |

**timeoutcascade, corrected.** An earlier version of this README said `timeoutcascade` failed validation, because most of its baseline attempts were INCONCLUSIVE on generator lag. The current file supersedes that: on a quieter host, with fleet start gated on host load, all 6 attempts were conclusive and correct. The target was not retuned; the earlier lag came from the load generator itself being descheduled on a busy host.

**Truth deviation on retrystorm.** My spec expected METASTABLE_LOAD_RECOVERABLE. The planted code has three retry layers with no backoff (up to 4 x 3 x 3 store calls per request), and the store keeps serving abandoned calls, so the storm does not clear at half load. `bench/targets/retrystorm/truth.yaml` now accepts either METASTABLE class and says why.

### The CI gate and the sandbox

<!-- src: results/S_check_mailgate.json#run.redline_tuple -->
- **`redline check` on a confirmed mailgate finding.** An earlier `redline run` on mailgate (extractor baseline suspects, fast profile) reached CONFIRMED_UNEXPLAINED with a traced edge of load 1.35x at 8 cores with 2 replicas lost for 12 s, and exported its scenarios. The Fixer's patch on that run built but crashed the gateway, so I wrote the fix by hand. `redline check` passed on the fixed code and failed after I reverted it. The failure was fail-closed on an INCONCLUSIVE rerun (the host was busy), not a clean "verdict worsened". Source: `results/S_check_mailgate.json`.

<!-- src: results/S_toxiproxy_edge.json#added_ms, results/S_toxiproxy_edge.json#median_during_ms, results/S_toxiproxy_edge.json#median_before_ms, results/S_toxiproxy_edge.json#median_after_ms -->
- **Toxiproxy on dependency edges.** A latency toxic on the gateway to store edge added a median 301.3 ms, measured from inside the gateway container (1.7 ms before, 303 ms during, 1.3 ms after).
- **No egress.** Target containers could not open a TCP connection or resolve DNS during a run in every case tested, and could when the target opted in. Source: `results/S_sandbox_egress.json`.

<!-- src: results/S_web_perf.json#fps_mean, results/S_web_perf.json#particles -->
- **Web app.** The topology canvas held a mean of 119.63 fps with 200 particles in Chrome on a 120 Hz display.

### Stretch work, honestly partial

<!-- src: results/S_sregym.json#trials[5].generator_lag_mean, results/S_sregym.json#trials[11].generator_lag_mean, results/S_sregym.json#trials[5].surge -->
- **SREGym drill (unresolved).** On the DeathStarBench Hotel Reservation drill under kind, a 3x surge with a node CPU cap left goodput at 0 through recovery in 5 of 5 runs, but every one was INCONCLUSIVE on generator lag (from 2.1% to 22.9%), because the Docker VM stalled under load. No confirmation is claimed. Source: `results/S_sregym.json`.
- **Wild runs (partial).** Five pinned open-source services (OpenFGA, Dex, PostgREST, Memos, Hasura) were STABLE 3 of 3 at baseline under the fleet (`results/S6_baseline.json`). Sweeps on three of them confirmed nothing. There are no candidate findings.

**Model spend: zero dollars.** Every model call ran on a local Ollama model. Paid providers exist in code but refuse to run.

## The judge, plainly

<!-- inputs: judge.stable_frac=0.9, judge.collapse_frac=0.5 -->
The thresholds are in `configs/judge.yaml` and stored with every verdict. One clarification I added after a real trace: a trial is STABLE only if goodput stayed above 0.9 x G0 during the trigger **and** recovery goodput (G_rec) is at least 0.5 x G0. Before that, a run that held up during the trigger and then collapsed afterwards, still down at the end, could be called STABLE. The rule is stricter than my original spec, never looser, and it applies to controls too.


## Related work

- **Metastable failures.** Bronson et al. defined them (HotOS 2021). Huang et al. studied them in the wild (OSDI 2022) and found that many incidents had more than one trigger. Isaacs et al. (HotOS 2025) call stress tests on the real system the output operators trust, and list automatically generated stress tests in continuous testing as future work. Redline is my attempt at that, black-box.
- **CSnake** (EuroSys 2026, https://github.com/Purdue-PFL/CSnake) finds self-sustaining cascading failures with fault injection and causal stitching on Java bytecode. It goes deeper inside one runtime. Redline is black-box and language-agnostic.
- **SREGym** (https://github.com/SREGym/SREGym) is a benchmark for AI SRE agents with metastable drills. **Stability Sim** (https://github.com/marcbrooker/stability-sim) simulates metastable behavior in the browser.
- **Agentic chaos tools** already exist, for example AWS's Strands chaos engineering agents (https://github.com/aws-samples/sample-strands-chaos-engineering-agents), chaosctl (https://github.com/fall-of-aeon/chaosctl), and The Chaos Monkey Agent (https://github.com/arec1b0/the_chaos_monkey_agent).

What I think Redline adds is the combination: black-box search over several triggers at once (including CPU core count) with a recovery check, agent hypotheses that only a deterministic judge can confirm, fixes that are rerun before they are accepted, and a benchmark with ground truth and cost. The benchmark is the piece still missing.

## Microsoft's Nov 12 outage

<!-- inputs: product_name_microsoft=365 -->

Microsoft's public post-incident report for the Microsoft 365 outage of Nov 12-13, 2026 describes lock contention that was more likely on higher-core-count hardware than the hardware used for load testing, several conditions combining, and a slow recovery. That shape is why I built the `mailgate` target. `mailgate` is a toy service with the same failure shape as the one described in Microsoft's public report. It is not a reproduction of Microsoft's systems. I have no inside knowledge of them, and this project is not affiliated with Microsoft.

## What I do not claim

- Fleets are laptop scale (single-digit replicas). Nothing here says anything about behavior at production scale.
- "Metastable" is Redline's operational verdict with stated thresholds. It is not a proof.
- How much the agents help is whatever the benchmark measures, and it has not run. If the agents tie plain search on finding bugs, I will say so.
- An accepted fix means it passed my verify rule on a laptop fleet, not that it is correct. The one accepted agent fix so far removes a capacity cap.
- Findings on third-party software are candidates until their maintainers confirm them. Redline never files issues or PRs.
- Prior art exists for agentic chaos testing and for metastability analysis. My contribution is the combination above.
- AI coding agents wrote much of this code. I chose the problem, the design, and the verdict definitions, and I own the checks.

## More

- `docs/DESIGN.md`: protocol, verdicts, confirmation, attribution, fleet, search, edge tracing, fixer, durability.
- `docs/DEMO.md`: how to demo it (offline, live, and the CI gate).
- `docs/SAFETY.md`: what Redline touches and what it never does.
- `docs/REPORT.md`: every study and its status.
- `docs/MCP.md`: MCP server setup.

## License

Apache-2.0. See `LICENSE`.
