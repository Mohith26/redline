[//]: # (<!-- inputs: hotos_year=2021, osdi_year=2022, hotos25_year=2025, csnake_year=2026, zoo_bug_targets=12, zoo_clean_targets=3, mcp_tools=5, ci_edge_threshold_pct=15, baseline_goodput_tol_pct=2, baseline_p99_tol_pct=10 -->)

<!-- inputs: hotos_year=2021, osdi_year=2022, hotos25_year=2025, csnake_year=2026, zoo_bug_targets=12, zoo_clean_targets=3, mcp_tools=5, ci_edge_threshold_pct=15, baseline_goodput_tol_pct=2, baseline_p99_tol_pct=10, ms_nov12_year=2026, apache_version=2.0 -->

# Redline

Redline is a durability tester for backend services. You give it a repo, container image, or compose file. It builds the service in an isolated local sandbox, runs it as a small fleet behind a load balancer, drives realistic open-loop traffic, and hunts for the conditions that make the service collapse and stay collapsed after the trigger is gone (a "metastable failure", Bronson et al., HotOS 2021).

LLM agents read the code and propose specific suspects. A deterministic engine tests each suspect against the running service and is the only thing allowed to confirm a bug. For each confirmed bug Redline traces the edge, writes a standalone repro test, proposes a fix, and reruns to prove the fix moved the edge.

Status: engine built end-to-end; see notes/FINAL_REPORT.md for what runs and what is still templated (notes/ is gitignored and only on this machine).

## Quick start

```
make build
./bin/redline serve   # web UI on http://localhost:7070
./bin/redline run bench/targets/retrystorm --profile fast --llm cassette
```

## What it does

1. **Intake**: clones or opens the target, detects the build system, builds images.
2. **Fleet up**: starts a sandbox network and brings up the service as N replicas behind `rl-lb` (Redline's own Go load balancer) with dependencies in front of toxiproxy so Redline can inject latency, errors, and partitions on any edge.
3. **Investigate**: a Cartographer agent reads the code into a ServiceMap; per-class Suspect Hunters read only the files they care about and propose Hypotheses; the Planner picks experiments; the deterministic **Judge** classifies runs (STABLE, DEGRADED_RECOVERED, COLLAPSE_RECOVERED, METASTABLE and its LOAD_RECOVERABLE / STUCK variants, CRASH_LOOP, INCONCLUSIVE); a hypothesis is CONFIRMED only when 2 of 3 repeats match the predicted bad verdict and a matching control is STABLE.
4. **Trace**: for each confirmed hypothesis, bisect along the trigger lever to find the edge.
5. **Fix**: apply a minimal patch; rerun the repro and baseline; accept only if the bad verdict appears in 0 of 3, baseline goodput is within 2%, p99 within 10%, and the edge moved toward harsher conditions.
6. **Report**: write a Finding (headline + redline tuple + edge map + mechanism + repro + fix + before/after), a replay bundle for the web UI, and a scenario the CI gate can rerun.

## Design notes

- **Open-loop load matters.** Closed-loop generators slow down when the system slows down and hide metastable failures. `cmd/rl-load` uses Poisson arrivals at a configured rate, independent of response times, and records schedule lag per second.
- **The judge is deterministic.** Agents propose, the judge confirms. Thresholds live in `configs/judge.yaml` and are reported with every result.
- **The orchestrator is durable.** Every step has a deterministic ID and is idempotent; LLM calls are cassetted. SIGKILL at any step produces the same set of confirmed findings when a new process resumes.

## Surfaces

- CLI: `redline run <link>`, `redline check`, `redline bench`, `redline replay <id>`, `redline serve`, `redline mcp`.
- Web app: Vite + React + TypeScript; canvas topology with particle flow; collapse-replay player with shaded trigger bands; finding page with the redline sentence.
- CI gate: `redline check` reads `.redline/scenarios.yaml` and fails if a repro's verdict worsens or the edge moved more than 15 percent.
- MCP server: 5 tools for other AI clients to start investigations and read findings.

## Zoo

`bench/targets/` ships 12 small services with planted bugs (one per failure class: retry storms, cache stampedes, pool exhaustion, lock contention, GC spirals, lying health checks, fan-out amplification, thundering herd, timeout cascades, cold-start storms, sinkhole LBs, unbounded queues) plus 3 clean controls. Every target has a `truth.yaml` that Redline hides from the agents; a target's README describes the service, not the bug. See `docs/BENCH.md`.

## Related work

- Bronson et al., "Metastable Failures in Distributed Systems", HotOS 2021.
- Huang et al., "Metastable Failures in the Wild", OSDI 2022. https://github.com/lexiangh/Metastability
- Isaacs et al., "Analyzing Metastable Failures", HotOS 2025.
- CSnake, EuroSys 2026. https://github.com/Purdue-PFL/CSnake
- SREGym. https://github.com/SREGym/SREGym
- Stability Sim. https://github.com/marcbrooker/stability-sim

What Redline adds on top: black-box multi-trigger search with recovery checks, agent hypotheses confirmed only by a deterministic judge, verified fixes, and a benchmark with ground truth and dollar cost.

## Honesty

AI coding agents wrote much of this code. I chose the problem, the design, the verdict definitions, and I own the checks. The `mailgate` target is a toy service with the same failure shape as the one described in Microsoft's public report (Nov 12-13, 2026); Redline does not reproduce Microsoft's systems. Wild-run findings are candidates until maintainers confirm.

## License

<!-- inputs: license_version=-2.0 -->
Apache-2.0 (see LICENSE).
