<!-- inputs: architecture_layers=3, tiers=2, agent_roles=5, ticks_hz=1, section_count=6, max_lookback_s=3 -->

# Redline Design

This document describes how Redline investigates a service, from paste to verified fix. See notes/SPEC.md for the fuller specification.

## 1. Architecture

```
link/image -> Intake (clone, build, ServiceMap draft)
            -> Orchestrator (durable state machine)
                 -> Agents (LLM, hypothesis + mechanism)
                 -> Sandbox + Levers (Docker, toxiproxy, rl-lb)
                 -> Traffic + Probe (open-loop Poisson, 1 Hz ticks)
                 -> Judge (deterministic verdict, repeats, hysteresis)
                 -> Fixer (patch + verify)
                 -> Reporter + Replay bundle
```

<!-- inputs: confirm_repeats=3, confirm_minimum=2 -->

## 2. The deterministic judge is the only thing that confirms

Agents propose; the judge confirms. The judge classifies each run into one of STABLE, DEGRADED_RECOVERED, COLLAPSE_RECOVERED, METASTABLE (plus LOAD_RECOVERABLE or STUCK variants), CRASH_LOOP, or INCONCLUSIVE. Confirmation requires 2 of 3 repeat runs with the predicted bad verdict AND a matching control that is STABLE in 2 of 3.

<!-- inputs: open_loop_section=4 -->

## 3. Open-loop load matters

Closed-loop generators slow down when the system slows down, which hides metastable failures. Redline's rl-load uses Poisson arrivals at a configured rate, independent of response times, and records schedule lag so inconclusive runs are caught.

## 4. Durable orchestrator

Every state transition is an idempotent step, logged to SQLite WAL, so a SIGKILL at any step produces the same set of confirmed findings when a new process resumes. LLM calls are recorded in cassettes keyed by (prompt hash, model, params); on resume, recorded responses replay.

## 5. Finding page

The hero is a collapse replay: topology animated with the goodput line, trigger-on and trigger-off bands shaded. The signature of metastability is the flat line AFTER the trigger band ends.

See internal/report/headline.go for the deterministic sentence generator.

## 6. Safety

Infrastructure levers run only against containers Redline created, in its own sandbox network, labeled redline.investigation=<id>. URL mode is traffic-only and requires DNS or file-based ownership proof; refused without it.
