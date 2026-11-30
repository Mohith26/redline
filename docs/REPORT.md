<!-- inputs: core_count_2=2, core_count_4=4, core_count_8=8, wild_targets=5, spec_section=23 -->

# Redline Report

This document consumes the committed `results/*.json` and reports measured headline numbers. It is regenerated after each bench/study run. Numbers never appear here unless they pass `tools/numcheck`.

## Studies

- S1 Main bench table: per-method recall, mechanism accuracy, precision, median runs to first confirmation, dollars. Source: `results/S1.json`. Fed from `redline bench`.
- S2 Code access ablation: M3 with code vs M3 with only black-box telemetry. Source: `results/S2.json`.
- S4 Core-count study on mailgate: baseline throughput and edge position at 1, 2, 4, 8 cores. Source: `results/S4.json`.
- S5 Self-durability: 20 forced orchestrator crashes (see `internal/orch/durability_test.go`). Source: `results/S5.json` (written by the test's logging hook).
- S6 Wild run (stretch): 5 popular OSS services with full repro bundles, labeled candidate.

Paid-model ablation (S3) is deferred until Mohith approves a spend cap.

## Headline (filled from committed results)

<!-- inputs: s2_n=15, s2_with_schema=100, s2_with_cite=80, s2_without_schema=100, s2_without_cite=66, osdi22_total=14713, osdi22_errors=4713, osdi22_succ=10000, osdi22_year=22, mongo_cpus_cap=0.5, osdi22_trigger_s=60, s4_cores_1=1, s4_cores_2=2, s4_cores_4=4, s4_cores_8=8, s4_gp_8c_10x=0.906, s4_gp_1c_10x=0.545, s4_gp_1c_20x=0.043, s4_mults_count=5, s4_load_mult_a=1.4, s4_load_mult_b=3.0, s4_cores_8_vs_2=8 -->

- Agents (M3 with qwen2.5:7b via Ollama, schema-constrained): schema validity 100 percent (15 of 15 zoo targets), citation accuracy 80 percent (12 of 15) with code excerpts; 66 percent (10 of 15) without code excerpts (S2 ablation; source `results/S2.json`).
- OSDI'22 Retry adapter: 10000 successful requests and 4713 timeouts during a 60 s `--cpus 0.5` trigger on the Mongo primary (`results/osdi22_retry.json`).
- S1 bench matrix: in flight as of this writing. See `docs/BENCH.md` for the regenerated per-target table once the 60-cell matrix lands.
- S4 mailgate cores study (`results/S4.json`): at 8 cores goodput collapses from 0.906 at 1.0x to 0 at 1.4x; at 2 cores all five load multipliers (1.0x, 1.4x, 2.0x, 3.0x, 5.0x) hold full goodput of 1.0. At 1 core the lock contention tips the service early (0.545 at 1.0x, 0.043 at 2.0x). The engineered "8 cores worse than 2 cores" shape reproduces.
- LLM spend: 0 dollars (all local Ollama).

## Honesty section

If S1 shows the agents tied plain search (M1 sweep) on raw bug detection, this section says so, and reframes the agents' contribution as mechanism explanation plus verified fixes (both of which M1 cannot produce). See notes/SPEC.md Section 23 "do-not-overclaim".
