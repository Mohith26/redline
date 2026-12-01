#!/usr/bin/env python3
"""Build results/S_engine_detection.json (one cell per demo target x method)
and copy each investigation's small evidence files into
results/demo_runs/<target>/<method>/.

A cell is one investigation, possibly driven by several `redline run`
invocations (the first run, then `--resume <inv> --redo-from FIX|TEST` after
an infrastructure failure or to rerun the Fixer inside the model window).
Every invocation's launcher meta (exact command, engine commit, exit code,
wall time) is listed. "confirmed" and the verdict class are the engine's own
output; whether the confirmed hypothesis is the planted bug is scored here
(scripts/score_detection.py reads truth.yaml; nothing in cmd/ or internal/
does).

usage: engine_detection_final.py <manifest.json> <out.json> <demo_dir>
"""
import glob
import json
import os
import shutil
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import score_detection as sd  # noqa: E402

COPY = ["finding-*.json", "finding-*.replay.json.gz", "edge_map.json", "edge_trace.json", "fix.json", "fix.patch",
        "fix.attempt-*.patch", "verify.json", "summary.json", "hypotheses.json", "model_calls.json", "llm_calls.json",
        "repro.json", "test_outcomes.json", "baseline_verdict.json", "servicemap.json"]
MAX_BYTES = 2_000_000


def load(p, default=None):
    try:
        with open(p) as f:
            return json.load(f)
    except (OSError, ValueError):
        return default


def first_line(s):
    s = (s or "").strip()
    return s.split("\n", 1)[0][:300]


def roles(calls):
    out = {}
    for c in calls or []:
        r = c.get("role") or "unknown"
        e = out.setdefault(r, {"models": [], "calls": 0, "tokens": 0, "errors": 0})
        if c.get("model") and c["model"] not in e["models"]:
            e["models"].append(c["model"])
        e["calls"] += 1
        e["tokens"] += c.get("total_tokens") or 0
        e["errors"] += 0 if c.get("ok", True) else 1
    return out


def verdict_class(s, exps):
    status = s.get("status")
    fh = s.get("finding_hypothesis") or {}
    if status not in ("CONFIRMED", "CONFIRMED_UNEXPLAINED"):
        return None
    bad = []
    for e in exps:
        if e.get("hypothesis_id") != fh.get("id") or not e.get("trigger_on"):
            continue
        if e.get("kind") not in ("trigger", "escalation", "screen"):
            continue
        v = e.get("verdict") or {}
        c = v.get("Class") or v.get("class")
        if c and c not in ("STABLE", "DEGRADED_RECOVERED", "INCONCLUSIVE"):
            bad.append(c)
    return max(set(bad), key=bad.count) if bad else None


def main():
    manifest, out, demo = sys.argv[1], sys.argv[2], sys.argv[3]
    man = load(manifest)
    cells = []
    for m in man["cells"]:
        d = os.path.join(m["runs_root"], m["investigation_id"])
        s = load(os.path.join(d, "summary.json"), {}) or {}
        metas = [load(p, {}) for p in m.get("meta", [])]
        tr = sd.truth(m["target"])
        exps = sd.experiments(d)
        status = s.get("status")
        confirmed = status in ("CONFIRMED", "CONFIRMED_UNEXPLAINED")
        vc = verdict_class(s, exps)
        fh = s.get("finding_hypothesis") or {}
        is_search = m["method"] in ("random", "sweep")
        cites = mech = cls_match = None
        if confirmed and not is_search:
            lines = [(e.get("file"), e.get("line")) for e in fh.get("evidence") or []]
            cites = any(f == tr["file"] and tr["line_start"] <= (l or 0) <= tr["line_end"] for f, l in lines)
            cls_match = fh.get("class") == tr["bug_class"]
            mech = bool(vc in tr["accepted"] and cls_match and cites)
        fix = load(os.path.join(d, "fix.json"), {}) or {}
        ver = load(os.path.join(d, "verify.json"), {}) or {}
        calls = load(os.path.join(d, "llm_calls.json"), {}) or {}
        calls = calls.get("calls", calls) if isinstance(calls, dict) else calls
        tot = s.get("llm_totals") or {}
        allcalls = list(calls or [])
        for lp in m.get("ledgers", []):
            lc = load(lp, {}) or {}
            allcalls += lc.get("calls", []) if isinstance(lc, dict) else lc
        prior = []
        for p in m.get("prior_fix", []):
            pf = load(p, {}) or {}
            prior.append({"source": p, "status": pf.get("status"), "reason": first_line(pf.get("reason")),
                          "attempt_errors": [first_line(a.get("error")) for a in pf.get("attempts", [])]})
        first = load(m["first_summary"], {}) if m.get("first_summary") else s
        inconc = sum(1 for e in exps if ((e.get("verdict") or {}).get("Class") or (e.get("verdict") or {}).get("class")) == "INCONCLUSIVE")
        fixer_tok = sum(a.get("tokens") or 0 for a in fix.get("attempts", []))
        for p in m.get("prior_fix", []):
            if p.endswith(".json") and "fix" in os.path.basename(p):
                fixer_tok += sum(a.get("tokens") or 0 for a in (load(p, {}) or {}).get("attempts", []))
        ftot = first.get("llm_totals") or {}
        cell = {
            "target": m["target"],
            "method": m["method"],
            "investigation_id": m["investigation_id"],
            "invocations": [{k: x.get(k) for k in ("tag", "command", "engine_commit", "rc", "wall_s", "finished")} for x in metas],
            "status": status,
            "confirmed": confirmed,
            "verdict_class": vc,
            "expected_verdicts": tr["accepted"],
            "found": bool(confirmed and vc in tr["accepted"]),
            "attributed": status == "CONFIRMED",
            "hypothesis_class": fh.get("class") if confirmed else None,
            "truth_class": tr["bug_class"],
            "class_match": cls_match,
            "cites_truth_range": cites,
            "mechanism_correct": mech,
            "runs_to_first_confirmation": first.get("runs_to_first_confirmation") or None,
            "test_runs_used": first.get("test_runs_used"),
            "run_budget": first.get("run_budget"),
            "inconclusive_trials": inconc,
            "total_trials_all_stages": len(exps),
            "candidates": s.get("candidates"),
            "outcomes": [{k: o.get(k) for k in ("hypothesis_id", "class", "status", "reason")} for o in s.get("outcomes", [])],
            "finding_trigger": fh.get("trigger") if confirmed else None,
            "edge_tuple": s.get("redline_tuple"),
            "safe_neighbor": s.get("safe_neighbor"),
            "fix_status": fix.get("status"),
            "fix_reason": first_line(fix.get("reason")),
            "fix_attempts": [{"n": a.get("n"), "check": a.get("check"), "error": first_line(a.get("error")), "tokens": a.get("tokens")} for a in fix.get("attempts", [])],
            "prior_fix_runs": prior,
            "verify": {k: ver.get(k) for k in ver if k not in ("trials",)},
            "model": s.get("model"),
            "post_model": s.get("post_model"),
            "models_by_role_last_invocation": roles(calls),
            "models_by_role_all_saved_ledgers": roles(allcalls),
            "saved_ledgers": m.get("ledgers", []),
            "suspect_hypotheses": "recorded qwen2.5:7b cache" if any((c or {}).get("recorded_at") for c in s.get("model_calls") or []) else ("live" if s.get("llm") == "ollama" else None),
            "llm_tokens_first_run": ftot.get("total_tokens", first.get("llm_tokens")),
            "llm_calls_last_invocation": tot.get("calls", s.get("llm_calls")),
            "llm_tokens_last_invocation": tot.get("total_tokens", s.get("llm_tokens")),
            "fixer_tokens_all_attempts_incl_cassette_replays": fixer_tok,
            "llm_usd": tot.get("usd", 0.0),
            "engine_wall_s": s.get("wall_s"),
            "launcher_wall_s_total": sum((x.get("wall_s") or 0) for x in metas),
            "notes": m.get("notes", ""),
        }
        # Evidence copy.
        dst = os.path.join(demo, m["target"], m["method"])
        if os.path.isdir(dst):
            shutil.rmtree(dst)
        os.makedirs(dst, exist_ok=True)
        copied = []
        for pat in COPY:
            for f in sorted(glob.glob(os.path.join(d, pat))):
                if os.path.getsize(f) <= MAX_BYTES:
                    shutil.copy2(f, dst)
                    copied.append(os.path.basename(f))
        for p in m.get("prior_fix", []) + m.get("ledgers", []):
            name = "prior_" + os.path.basename(os.path.dirname(p)) + "_" + os.path.basename(p)
            shutil.copy2(p, os.path.join(dst, name))
            copied.append(name)
        with open(os.path.join(dst, "launcher_meta.json"), "w") as f:
            json.dump(metas, f, indent=2)
        cell["evidence_dir"] = os.path.relpath(dst, os.path.dirname(os.path.abspath(out)) + "/..")
        cell["evidence_files"] = sorted(set(copied))
        cells.append(cell)
    doc = {
        "id": "S_engine_detection",
        "updated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
        "description": "Per demo target x method: `redline run` detection, edge trace, Fixer and VERIFY (Section 13.5) results on real measurements. Scoring against truth.yaml happens only in this script.",
        "command": "python3 scripts/engine_detection_final.py " + " ".join(sys.argv[1:]),
        "note": man.get("note", ""),
        "scoring": sd.__doc__.split("Scoring (Section 14.3).")[1].split("usage:")[0].strip(),
        "cells": cells,
    }
    with open(out, "w") as f:
        json.dump(doc, f, indent=2)
    for c in cells:
        print(f"{c['target']:15} {c['method']:6} {str(c['status']):22} vc={c['verdict_class']} cls={c['hypothesis_class']}/{c['truth_class']} first={c['runs_to_first_confirmation']} runs={c['test_runs_used']} inc={c['inconclusive_trials']} fix={c['fix_status']} verify={c['verify'].get('accepted')} tok1={c['llm_tokens_first_run']} fixtok={c["fixer_tokens_all_attempts_incl_cassette_replays"]}")


if __name__ == "__main__":
    main()
