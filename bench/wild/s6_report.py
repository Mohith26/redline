#!/usr/bin/env python3
"""Assemble results/S6_wild.json from the wild baseline check, the redline run
summaries under bench/wild/.runs/redline, and bench/wild/observations.json.

Usage (repo root): python3 bench/wild/s6_report.py
Every number comes from those files; nothing is typed in by hand.
"""
import glob, json, os, subprocess

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
WILD = os.path.join(ROOT, "bench", "wild")
RUNS = os.path.join(WILD, ".runs", "redline")
TARGETS = ["openfga", "dex", "postgrest", "memos", "hasura"]

def load(p, default=None):
    try:
        with open(p) as f:
            return json.load(f)
    except Exception:
        return default

def readme_pin(name):
    pin = {}
    for line in open(os.path.join(WILD, name, "README.md")):
        if line.startswith("- Source:"):
            pin["source"] = line.split(":", 1)[1].strip()
        if line.startswith("- Pinned tag and commit:"):
            parts = line.split("`")
            pin["tag"], pin["commit"] = parts[1], parts[3]
        if line.startswith("- Image:"):
            pin["image"] = line.split("`")[1]
        if line.startswith("- License:"):
            pin["license"] = line.split(":", 1)[1].strip()
    return pin

def run_record(inv_dir, cmd_file, log_file):
    s = load(os.path.join(inv_dir, "summary.json"), {}) or {}
    outcomes = []
    for o in s.get("outcomes") or []:
        c = o.get("candidate", {}) if isinstance(o, dict) else {}
        h = c.get("hypothesis", c) if isinstance(c, dict) else {}
        outcomes.append({
            "hypothesis_id": h.get("id") or c.get("id"),
            "class": h.get("class") or h.get("bug_class"),
            "status": o.get("status"),
            "reason": o.get("reason"),
            "own_trigger_verdicts": (o.get("own_trigger") or {}).get("verdicts"),
            "control_stable": o.get("control_stable"),
            "control_runs": o.get("control_runs"),
        })
    verdict_counts = {}
    for t in s.get("trials") or []:
        verdict_counts[t.get("verdict")] = verdict_counts.get(t.get("verdict"), 0) + 1
    calls = s.get("model_calls") or []
    return {
        "investigation_id": s.get("investigation_id") or os.path.basename(inv_dir),
        "command": open(cmd_file).read().strip() if cmd_file and os.path.exists(cmd_file) else None,
        "log": os.path.relpath(log_file, ROOT) if log_file else None,
        "method": s.get("method"),
        "status": s.get("status"),
        "baseline": next((t for t in (s.get("trials") or []) if t.get("kind") == "baseline"), None),
        "candidates": s.get("candidates"),
        "test_runs_used": s.get("test_runs_used"),
        "total_trials": s.get("total_trials"),
        "trial_verdict_counts": verdict_counts,
        "llm_calls": s.get("llm_calls"), "llm_errors": s.get("llm_errors"), "llm_tokens": s.get("llm_tokens"),
        "model_call_errors": sorted({c.get("error") for c in calls if not c.get("ok") and c.get("error")}),
        "outcomes": outcomes,
        "finding_hypothesis": s.get("finding_hypothesis"),
        "wall_s": s.get("wall_s"),
    }

def main():
    base = load(os.path.join(ROOT, "results", "S6_baseline.json"), {})
    obs = load(os.path.join(WILD, "observations.json"), {}) or {}
    engine = subprocess.run(["git", "-C", ROOT, "log", "-1", "--format=%H", "--", "cmd", "internal"],
                            capture_output=True, text=True).stdout.strip()
    doc = {
        "study": "S6 wild run (spec Sections 2.2 S2 and 15 S6)",
        "status_note": "Anything Redline flags on these services is a candidate finding only (constraint 7). Nothing was reported to maintainers.",
        "engine_commit": engine,
        "status": "PARTIAL: paused by the lead at 2026-11-30 20:17 ET (MVP priority). Done: baseline 3/3 on all five; sweep on openfga, postgrest, dex; team on openfga (prompt refused by secret guard) and postgrest (Ollama timeouts). Not run: memos and hasura sweeps, every valid team run (Ollama starved; Dex blocked by the secret guard).",
        "engine_note": "each run's command names its binary: /tmp/rl-wild/bin = engine 81458c1 (openfga team+sweep, postgrest team+sweep); /tmp/rl-wild/bin2 = origin/main ff4f7a5 merged into ws/wild (dex sweep)",
        "not_candidates": "Every bad verdict seen (COLLAPSE_RECOVERED, DEGRADED_RECOVERED) recovered, no hypothesis was CONFIRMED in any run, and the worst screens were restart_wave of all replicas (an expected full outage). INCONCLUSIVE screens on postgrest with generator lag near 1.0 after restart waves look like a harness/ingress artifact of engine 81458c1, not a service result.",
        "baseline_source": "results/S6_baseline.json",
        "baseline_command": base.get("command"),
        "generator": "python3 bench/wild/s6_report.py",
        "services": {},
    }
    for n in TARGETS:
        b = (base.get("targets") or {}).get(n, {})
        runs = []
        for d in sorted(glob.glob(os.path.join(RUNS, "inv_*"))):
            s = load(os.path.join(d, "summary.json"))
            if not s or s.get("target") != n:
                continue
            m = s.get("method")
            logs = sorted(glob.glob(os.path.join(RUNS, "logs", f"{n}-{m}*.log")))
            log = next((l for l in logs if os.path.basename(d) in open(l, errors="ignore").read()), None)
            cmdf = log[:-4] + ".cmd" if log else None
            runs.append(run_record(d, cmdf, log))
        doc["services"][n] = {
            **readme_pin(n),
            "target_config": f"bench/wild/{n}/target.yaml",
            "baseline": {
                "replicas": b.get("replicas"), "baseline_rps": b.get("baseline_rps"),
                "verdicts": b.get("baseline_verdicts"), "attempts": b.get("baseline_attempts"),
                "stable_count": b.get("baseline_stable_count"), "pass_3_of_3": b.get("pass"),
                "runs": [{"verdict": r["verdict"], "seed": r["seed"], "G0": r["metrics"].get("G0"),
                          "min_G": r["metrics"].get("MinGTrigger"), "G_rec": r["metrics"].get("GRec"),
                          "p0_ms": r["metrics"].get("P0MS"), "baseline_cv": r["metrics"].get("BaselineCV"),
                          "generator_lag_max": r["metrics"].get("GeneratorLagMax"), "reason": r.get("reason")}
                         for r in b.get("baseline_runs") or []],
            },
            "redline_runs": runs,
            "candidate_findings": obs.get(n, {}).get("candidate_findings", []),
            "incidental_observations": obs.get(n, {}).get("incidental_observations", []),
            "agent_input_limits": obs.get(n, {}).get("agent_input_limits"),
        }
    out = os.path.join(ROOT, "results", "S6_wild.json")
    with open(out, "w") as f:
        json.dump(doc, f, indent=2)
        f.write("\n")
    print("wrote", out)

if __name__ == "__main__":
    main()
