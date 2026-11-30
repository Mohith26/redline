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

## Headline (placeholder; filled by bench runs)

- Found: template.
- Mechanism correct: template.
- Precision on controls: template.
- Median runs to first confirmation: template.
- Edge accuracy: template.
- LLM spend: $0 (local Ollama).

## Honesty section

If S1 shows the agents tied plain search (M1 sweep) on raw bug detection, this section says so, and reframes the agents' contribution as mechanism explanation plus verified fixes (both of which M1 cannot produce). See notes/SPEC.md Section 23 "do-not-overclaim".
