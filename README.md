<!-- inputs: default_port=7070, apache=2.0 -->

# Redline

> Paste a repo and Redline finds the exact conditions that take your service down and keep it down, hands you a test that reproduces it and a fix it has already verified, and I measured how much the AI agents actually help versus plain search.

That sentence is the goal. The Results section below says how much of it the committed results support today, and what is still pending.

## What it does

Load tests usually pass. Then production falls over under a mix of conditions that no single test combined, and it stays down after the trigger is gone. That shape is called a metastable failure (Bronson et al., HotOS 2021). Redline hunts for it on a real running service.

You point Redline at a service. It builds it in a local Docker sandbox, runs the entry service as a small fleet behind its own load balancer, and drives open-loop traffic. LLM agents read the code and propose suspects, like "client retries with no backoff here" or "one global lock on this hot path". A deterministic judge tests each suspect against the running service. The judge is the only thing that can confirm a bug. For a confirmed bug, Redline traces the edge where the service tips over, writes a repro scenario, asks a Fixer agent for a patch, and reruns the experiment to check that the patch moved the edge.

It has four surfaces: a CLI, a local web app with a live investigation view and a collapse replay, a CI gate (`redline check`), and an MCP server (`redline mcp`).

## Screenshots

These are captures of `redline serve` reading real recorded runs. Notes on each image are in `docs/img/README.md`.

![Start page with a recorded run playing on the topology](docs/img/start-page-dark.png)

![Live investigation streamed over SSE, with the Case Board](docs/img/live-investigation-dark.png)

![Finding page with the collapse replay and trigger bands](docs/img/finding-hero-dark.png)

## Quickstart

<!-- inputs: go_version=1.26, node_version=22 -->

You need Go 1.26, Node 22 or newer with pnpm, and Docker for real investigations. Everything up to `redline serve` works without Docker.

```sh
make build                      # builds the web app, then bin/redline, bin/rl-lb, bin/rl-load
./bin/redline --help

# Inspect a recorded collapse replay that ships with the repo
./bin/redline replay web/public/bundles/retrystorm-agg-100-1796031468067608000.replay.json.gz

# Web app on http://127.0.0.1:7070 (open /replay to play the shipped bundles)
./bin/redline serve

# A real investigation (needs Docker): build, fleet, investigate, report
./bin/redline run bench/targets/retrystorm --profile fast --llm cassette
```

`--llm cassette` replays recorded local-model responses from `cassettes/`, so the agent layer is deterministic. `--llm ollama` (the default) calls a local Ollama model (`qwen2.5:7b`) and records a new cassette under `runs/<id>/`. Run artifacts land in `runs/<investigation id>/`.

Today `redline run` takes a local directory that has a `compose.yaml` or a `Dockerfile`. GitHub URLs, image references, and URL mode are refused with a clear message (see `docs/SAFETY.md`).

## How it works

<!-- inputs: steps=6 -->

1. **Intake.** Redline copies the target into `runs/<id>/worktree`, builds it with `docker compose`, and extracts a ServiceMap (routes, timeouts, retries, pools, locks, caches) with file and line evidence. No LLM is involved in this step.
2. **Fleet.** The entry service runs as the replica count in `target.yaml` behind `rl-lb`, Redline's own Go load balancer, on an internal Docker network with no route out.
3. **Suspects.** Suspect agents (one per failure class, or one agent for the single-agent method) read the ServiceMap and the cited source files and return hypotheses in a strict JSON schema. A hypothesis whose quoted code is not at the cited line is dropped.
4. **Judge.** Each hypothesis runs as experiments under a fixed protocol: baseline, trigger window, recovery window, and a hysteresis probe when the service did not recover. The judge classifies each run from goodput alone, with thresholds from `configs/judge.yaml`. A hypothesis is confirmed only if its bad verdict shows up in 2 of 3 repeats and the matching control (same environment, trigger off) is STABLE in 2 of 3.
5. **Edge.** For a confirmed finding, Redline bisects each numeric trigger lever toward the harmless end to find the smallest value that still breaks the service, then fills a small 2D edge map.
6. **Fix and verify.** A Fixer agent proposes exact edits to the cited files. Redline applies them, rebuilds, and reruns. It accepts the fix only if the bad verdict is gone, baseline goodput and p99 did not regress, and the edge moved toward harsher conditions.

`docs/DESIGN.md` has the exact rules, each tied to the file that implements it.

## Results

Every number here comes from a file in `results/`. Anything without a committed result says pending.

<!-- inputs: load_1_0=1.0, load_1_4=1.4, load_5_0=5.0, zoo_bug_targets=12, display_hz=120 -->

- **Main benchmark (S1): pending.** The 12 planted-bug targets, the 3 clean controls, and the four methods (random, sweep, single agent, team) have not finished a valid run on the current engine. Until `results/S1.json` exists, I make no claim about how often Redline finds bugs or whether the agents beat plain search.
- **Zoo validation: pending.** `results/zoo_validation.json` is a partial run. A target counts as validated only when its known trigger gives the expected verdict in 3 of 3 runs and its baseline is STABLE in 3 of 3.
- **Agent output quality.** With `qwen2.5:7b` running locally, suspect hypotheses were schema-valid <!-- src: results/agents_llm_report.json#schema_validity_pct, results/agents_llm_report.json#n --> 100% of the time across 15 zoo targets, and the quoted code was at the cited line 80% of the time <!-- src: results/agents_llm_report.json#citation_accuracy_pct -->.
- **Code access (S2, citation side only).** Given code excerpts, 12 of 15 hypotheses cited correctly (80%). Given only the ServiceMap topology, 10 of 15 did (66%). <!-- src: results/S2.json#summary.with_code, results/S2.json#summary.topology_only --> This measures citations, not bug finding. The detection half of S2 is pending with S1.
- **Core-count shape on mailgate (S4, first measurement).** At 8 cores, goodput was 0.906 at 1.0x baseline load and 0 at 1.4x. At 2 cores it held 1.0 at every load up to 5.0x. <!-- src: results/S4.json#rows[3], results/S4.json#rows[1] --> This was measured at an earlier commit, on an earlier version of mailgate, with a single constant-rate protocol, before the current judge protocol and a load balancer fix. A re-run is pending, so treat it as a first look, not a result.
- **Orchestrator durability (S5).** The orchestrator resumed to the same final state after 20 forced crashes in the durability test. <!-- src: results/S5.json#runs.crashes_injected --> That test rebuilds the orchestrator in-process over fake steps. A SIGKILL test of a real investigation is pending.
- **OSDI'22 Retry example.** The upstream example ran locally through my adapter: 14,713 requests with 4,713 errors during a 60 s CPU throttle of the Mongo primary. <!-- src: results/osdi22_retry.json#results, results/osdi22_retry.json#trigger.duration_s --> This shows the adapter works. It is not a reproduction of the paper's figures.
- **Web app.** The topology canvas held a mean of 119.63 fps with 200 particles in Chrome on a 120 Hz display. <!-- src: results/S_web_perf.json#fps_mean, results/S_web_perf.json#particles -->
- **LLM spend.** Zero dollars. Every model call in these results ran on a local Ollama model. Paid providers exist in code but stay disabled.

## Related work

- **Metastable failures.** Bronson et al. defined them (HotOS 2021). Huang et al. studied them in the wild (OSDI 2022) and found that many incidents had more than one trigger. Their code (https://github.com/lexiangh/Metastability) is where my OSDI'22 adapter comes from. Isaacs et al. (HotOS 2025) call stress tests on the real system the output operators trust, and list automatically generated stress tests in continuous testing as future work. Redline is my attempt at that, black-box.
- **CSnake** (EuroSys 2026, https://github.com/Purdue-PFL/CSnake) finds self-sustaining cascading failures with fault injection and causal stitching on Java bytecode. It goes deeper inside one runtime. Redline is black-box and language-agnostic.
- **SREGym** (https://github.com/SREGym/SREGym) is a benchmark for AI SRE agents with metastable drills. **Stability Sim** (https://github.com/marcbrooker/stability-sim) simulates metastable behavior in the browser.
- **Agentic chaos tools** already exist, for example AWS's Strands chaos engineering agents (https://github.com/aws-samples/sample-strands-chaos-engineering-agents), chaosctl (https://github.com/fall-of-aeon/chaosctl), and The Chaos Monkey Agent (https://github.com/arec1b0/the_chaos_monkey_agent).

What I think Redline adds is the combination: black-box search over several triggers at once (including CPU core count) with a recovery check, agent hypotheses that only a deterministic judge can confirm, fixes that are rerun before they are accepted, and a benchmark with ground truth and cost. The benchmark part is the piece still pending.

## Microsoft's Nov 12 outage

<!-- inputs: product_name_microsoft=365 -->

Microsoft's public post-incident report for the Microsoft 365 outage of Nov 12-13, 2026 describes lock contention that was more likely on higher-core-count hardware than the hardware used for load testing, several conditions combining, and a slow recovery. That shape is why I built the `mailgate` target. `mailgate` is a toy service with the same failure shape as the one described in Microsoft's public report. It is not a reproduction of Microsoft's systems. I have no inside knowledge of them, and this project is not affiliated with Microsoft.

## What I do not claim

- Fleets are laptop scale (single-digit replicas). Nothing here says anything about behavior at production scale.
- "Metastable" is Redline's operational verdict with stated thresholds. It is not a proof.
- How much the agents help is whatever S1 and S2 measure. Those results are pending. If the agents tie plain search on finding bugs, I will say so.
- Findings on third-party software are candidates until their maintainers confirm them. Redline never files issues or PRs.
- Prior art exists for agentic chaos testing and for metastability analysis. My contribution is the combination above.
- AI coding agents wrote much of this code. I chose the problem, the design, and the verdict definitions, and I own the checks.

## More

- `docs/DESIGN.md`: architecture, protocol, verdicts, confirmation, search, edge tracing, fixer, durability, agents.
- `docs/SAFETY.md`: what Redline touches and what it never does.
- `docs/BENCH.md`: the zoo and the benchmark tables (generated from `results/S1.json`).
- `docs/REPORT.md`: the studies and their status.
- `docs/DEMO.md`: the three-minute walkthrough.
- `docs/MCP.md`: MCP server setup.

## License

Apache-2.0. See `LICENSE`.
