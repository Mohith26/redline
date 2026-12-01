<!-- inputs: default_port=7070, apache=2.0, plan_bug_targets=12, plan_controls=3, plan_methods=4, run_minutes_estimate_low=15, run_minutes_estimate_high=30, display_hz=120 -->

# Redline

> Paste a repo and Redline finds the exact conditions that take your service down and keep it down, hands you a test that reproduces it and a fix it has already verified, and I measured how much the AI agents actually help versus plain search.

That sentence is where I am headed. This release (`v0.1.0`) is an MVP. The box below says what works today and what does not, and the Results section only quotes committed results files.

> **MVP status (`v0.1.0`)**
>
> **Works today**
> - `redline run` end to end on the demo targets `mailgate`, `sinkhole`, and `timeoutcascade`: build, fleet behind my own load balancer, open-loop traffic, suspects, test, and a report.
> - A deterministic judge with thresholds in `configs/judge.yaml`. No model can confirm a bug.
> - Sweep search (`--method sweep`), which confirms collapses without any model.
> - The agent team on a local `qwen2.5:7b`, replayed from recorded hypotheses in `cassettes/hypotheses/` so runs do not depend on a live model.
> - Edge tracing (bisect the trigger levers to the smallest value that still breaks the service).
> - A Fixer agent whose patch is applied, rebuilt, and rerun before anything is accepted.
> - `redline check`, a CI gate that reruns exported repros and fails closed.
> - `redline serve`, a local web app with live investigations, a collapse replay, and an offline demo mode (`/demo/<id>`).
> - `redline mcp`, an MCP server with five tools.
>
> **Not done yet**
> - The full S1 benchmark matrix (12 bug targets, 3 controls, 4 methods). No detection rate is claimed.
> - The measurement of agents versus plain search. I do not claim the agents help yet.
> - Validation of `retrystorm`, `herdlock`, and `fanout` (and of `stampede`, `unboundq`, `gcspiral`, `clean-py`).
> - Wild runs on open-source services are partial: baselines only, no candidate findings.
> - The SREGym metastable drill is unresolved (every trigger run was INCONCLUSIVE).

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

# Web app on http://127.0.0.1:7070 (no Docker). Open /demo/inv_20261130223029_52897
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

Every number here comes from a committed file in `results/`, checked by `tools/numcheck`. Nothing without a file is claimed.

### Zoo validation (are the planted bugs real?)

A bug target passes when its known trigger gives the expected verdict in 3 of 3 conclusive runs and its baseline is STABLE in 3 of 3 (fast profile, 6 replicas). One file per target lives in `results/zoo_validation/`.

<!-- src: results/zoo_validation/mailgate.json#result.known_trigger, results/zoo_validation/mailgate.json#result.baseline_rps -->
- **mailgate: pass.** With 8 cores, client retries 3 with no backoff, load held at 1.5x of 130 requests per second, and 2 of 6 replicas hung for 20 s, the verdict was METASTABLE_STUCK in 3 of 3 conclusive runs (one more attempt was INCONCLUSIVE and replaced). Baseline STABLE 3 of 3.

<!-- src: results/zoo_validation/sinkhole.json#result.baseline_rps, results/zoo_validation/sinkhole.json#result.known_trigger, results/zoo_validation/sinkhole.json#result.trigger_runs[2].metrics.MinGTrigger, results/zoo_validation/sinkhole.json#result.trigger_runs[0].metrics.MinGTrigger -->
- **sinkhole: pass.** With least-connections balancing at 120 requests per second, restarting one replica for 30 s gave COLLAPSE_RECOVERED in 3 of 3 runs, with goodput falling to 0.37 to 0.38 of baseline. Baseline STABLE 3 of 3.

<!-- src: results/zoo_validation/timeoutcascade.json#result.known_trigger, results/zoo_validation/timeoutcascade.json#result.baseline_rps, results/zoo_validation/timeoutcascade.json#result.baseline_runs[2].metrics.GeneratorLagMean, results/zoo_validation/timeoutcascade.json#result.baseline_runs[3].metrics.GeneratorLagMean -->
- **timeoutcascade: fail.** The trigger (a 1.6x surge for 30 s over 140 requests per second, 1000 ms client timeout, no retries) gave COLLAPSE_RECOVERED in 3 of 3. But only 2 of 7 baseline attempts were conclusive; the other 5 were INCONCLUSIVE on the generator-lag gate (mean lag from 4.9% to 47.9%), even on a quiet host. I do not know the cause yet, so this target does not count as validated.
- **retrystorm: not validated.** The last committed attempt never started because the Docker build could not reach the image registry. Earlier attempts in the git history had STABLE baselines and METASTABLE_STUCK trigger runs, but never 3 conclusive trigger runs.
- **Other targets.** `clean-go`, `clean-node` (controls) and `poolhog` pass. `liarhealth` and `coldstart` pass in their own files, on an older harness setting whose out-of-memory events were not checked. `herdlock` fails: its trigger gives METASTABLE_STUCK 3 of 3 instead of the expected COLLAPSE_RECOVERED. `fanout` was retuned but not run. `stampede`, `unboundq`, `gcspiral`, and `clean-py` have no result on the current harness.

**Truth deviation on retrystorm.** My spec expected METASTABLE_LOAD_RECOVERABLE. The planted code has three retry layers with no backoff (up to 4 x 3 x 3 store calls per request), and the store keeps serving abandoned calls, so the storm does not clear at half load. `bench/targets/retrystorm/truth.yaml` now accepts either METASTABLE class and says why.

### The engine on real runs

<!-- src: results/S_check_mailgate.json#run.redline_tuple -->
- **A confirmed mailgate finding and `redline check`.** A `redline run` on mailgate (extractor baseline suspects, fast profile) reached CONFIRMED_UNEXPLAINED: bad 2 of 2 at its own trigger, controls STABLE 2 of 2, no claimed mechanism signal seen. The traced edge was load 1.35x at 8 cores with 2 replicas lost for 12 s.
- **The Fixer did not produce a working fix there.** Its patch built but crashed the gateway, so FIX was recorded failed and nothing was accepted. To test the CI gate I wrote the fix by hand. `redline check` on the exported scenarios passed on the fixed code and failed after I reverted it. The failure was fail-closed on an INCONCLUSIVE rerun (the host was busy), not a clean "verdict worsened". Source: `results/S_check_mailgate.json`.
- **Sweep on sinkhole and timeoutcascade.** Both recorded demo investigations (`results/web_demo_bundles.json`) confirmed a collapse with sweep search as CONFIRMED_UNEXPLAINED. Sweep suspects carry no mechanism, so "unexplained" is expected there.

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
