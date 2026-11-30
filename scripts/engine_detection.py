#!/usr/bin/env python3
"""Aggregate `redline run` investigations into results/S_engine_detection.json.

Each run directory (one per `redline run` invocation) holds meta.json (written
by the launcher: target, method, llm, rc, wall_s, command) and one
inv_*/summary.json written by the engine's REPORT stage. Nothing here reads
truth.yaml: "confirmed" is the engine's own verdict. Whether the confirmed
hypothesis matches the planted bug is scored separately by the bench harness.

usage: engine_detection.py <runs_root> <out.json> [--note TEXT]
"""
import glob
import json
import os
import sys
import time


def load(p):
    with open(p) as f:
        return json.load(f)


def main():
    root, out = sys.argv[1], sys.argv[2]
    note = ""
    if "--note" in sys.argv:
        note = sys.argv[sys.argv.index("--note") + 1]
    cells = []
    for d in sorted(glob.glob(os.path.join(root, "*"))):
        mp = os.path.join(d, "meta.json")
        if not os.path.exists(mp):
            continue
        meta = load(mp)
        sums = sorted(glob.glob(os.path.join(d, "inv_*", "summary.json")))
        cell = {
            "run_dir": os.path.basename(d),
            "target": meta.get("target"),
            "method": meta.get("method"),
            "llm": meta.get("llm"),
            "exit_code": meta.get("rc"),
            "wall_s": meta.get("wall_s"),
            "command": meta.get("command"),
        }
        if not sums:
            cell["status"] = "NO_SUMMARY"
            cell["error"] = tail(os.path.join(d, "run.log"))
            cells.append(cell)
            continue
        s = load(sums[-1])
        fix = s.get("fix") or {}
        ver = s.get("verify") or {}
        cell.update({
            "investigation_id": s.get("investigation_id"),
            "status": s.get("status"),
            "confirmed": s.get("status") in ("CONFIRMED", "CONFIRMED_UNEXPLAINED"),
            "mechanism_attributed": s.get("status") == "CONFIRMED",
            "profile": s.get("profile"),
            "replicas": meta.get("replicas"),
            "test_runs_used": s.get("test_runs_used"),
            "run_budget": s.get("run_budget"),
            "runs_to_first_confirmation": s.get("runs_to_first_confirmation") or None,
            "total_trials": s.get("total_trials"),
            "llm_calls": s.get("llm_calls"),
            "llm_tokens": s.get("llm_tokens"),
            "llm_errors": s.get("llm_errors"),
            "candidates": s.get("candidates"),
            "model_calls": s.get("model_calls"),
            "outcomes": s.get("outcomes"),
            "verdicts": [{k: t.get(k) for k in ("n", "kind", "hypothesis_id", "verdict", "g0", "min_g_trigger", "g_rec", "surge", "trigger_s")} for t in s.get("trials", [])],
            "redline_tuple": s.get("redline_tuple"),
            "edge_map": s.get("edge_map"),
            "fix_status": fix.get("status"),
            "fix_reason": fix.get("reason"),
            "verify_accepted": ver.get("accepted"),
            "verify_reason": ver.get("reason"),
            "finding_path": s.get("finding_path"),
            "replay_path": s.get("replay_path"),
            "thresholds": s.get("thresholds"),
        })
        cells.append(cell)
    doc = {
        "generated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
        "description": "Per-target, per-method detection results of `redline run` on the current engine (Section 8.1 protocol per trial, Section 8.3 confirmation, Section 8.4 attribution). One cell per redline run invocation.",
        "note": note,
        "cells": cells,
        "summary": summarize(cells),
    }
    with open(out, "w") as f:
        json.dump(doc, f, indent=2)
    print("wrote", out, len(cells), "cells")


def summarize(cells):
    by = {}
    for c in cells:
        k = "%s/%s" % (c.get("target"), c.get("method"))
        by.setdefault(k, []).append(c.get("status"))
    return by


def tail(p, n=600):
    try:
        with open(p) as f:
            return f.read()[-n:]
    except OSError:
        return ""


if __name__ == "__main__":
    main()
