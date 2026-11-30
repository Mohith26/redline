# Redline

Redline is a durability tester for backend services. Give it a repo, image, or compose file. It builds the service in an isolated local sandbox, runs it as a small fleet behind a load balancer, drives open-loop traffic, and hunts for the conditions that make the service collapse and stay collapsed after the trigger is gone (a "metastable failure").

LLM agents read the code and propose specific suspects. A deterministic engine tests each suspect against the running service and is the only thing allowed to confirm a bug. For each confirmed bug, Redline traces the exact edge, writes a standalone repro test, proposes a fix, and reruns to prove the fix moved the edge.

Status: in progress; see notes/ (gitignored) for the overnight build log.

## Quick start (target)

```bash
make build
./bin/redline run bench/targets/retrystorm --profile fast --llm cassette
./bin/redline serve   # local web UI on http://localhost:7070
```

## Related work

- Bronson et al., "Metastable Failures in Distributed Systems", HotOS 2021.
- Huang et al., "Metastable Failures in the Wild", OSDI 2022. https://github.com/lexiangh/Metastability
- Isaacs et al., "Analyzing Metastable Failures", HotOS 2025.
- CSnake, EuroSys 2026. https://github.com/Purdue-PFL/CSnake
- SREGym. https://github.com/SREGym/SREGym
- Stability Sim. https://github.com/marcbrooker/stability-sim

What Redline adds on top of these: black-box multi-trigger search with recovery checks, agent-proposed hypotheses that only a deterministic judge can confirm, verified fixes, and a benchmark with ground truth and cost.

## License

Apache-2.0 (see LICENSE).
