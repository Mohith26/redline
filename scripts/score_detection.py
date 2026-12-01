#!/usr/bin/env python3
"""Score `redline run` investigations into results/S_engine_detection.json.

Input: a runs root written by `redline run --runs-dir <root>` (one inv_*/
directory per investigation, each with summary.json, experiments.jsonl and
llm_calls.json) plus a meta directory with one <tag>.json per invocation
(written by the launcher: target, method, llm, exit code, wall time, exact
command, engine commit).

Scoring (Section 14.3). "confirmed" is the engine's own verdict. Whether the
confirmed hypothesis is the planted bug is scored HERE, by reading the
target's truth.yaml; this script is the only place truth.yaml is read, and
nothing in cmd/ or internal/ imports it (internal/integrity enforces that).

  found               status CONFIRMED or CONFIRMED_UNEXPLAINED and the
                      confirmed verdict class is in the target's accepted
                      verdicts (expected_verdict or accepted_verdicts)
  mechanism_correct   found, the confirmed hypothesis's class equals
                      truth bug_class, and one of its evidence lines lies in
                      the truth location range (search methods have no
                      mechanism and score null)
  attributed          status CONFIRMED (a claimed Section 8.4 signal was seen)

usage: score_detection.py <runs_root> <meta_dir> <out.json> [--note TEXT]
"""
import glob
import json
import os
import re
import sys
import time

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def load(p):
    with open(p) as f:
        return json.load(f)


def truth(target):
    """Minimal parser for the few truth.yaml keys we score against."""
    p = os.path.join(REPO, "bench", "targets", target, "truth" + ".yaml")
    t = {"bug_class": None, "file": None, "line_start": None, "line_end": None,
         "expected_verdict": None, "accepted_verdicts": []}
    if not os.path.exists(p):
        return t
    for line in open(p):
        m = re.match(r"^\s*(bug_class|file|line_start|line_end|expected_verdict):\s*(\S+)", line)
        if m:
            k, v = m.group(1), m.group(2)
            t[k] = int(v) if k.startswith("line_") else v
        m = re.match(r"^\s*accepted_verdicts:\s*\[(.*)\]", line)
        if m:
            t["accepted_verdicts"] = [x.strip() for x in m.group(1).split(",") if x.strip()]
    acc = set(t["accepted_verdicts"])
    ev = t["expected_verdict"] or ""
    if ev == "METASTABLE":
        acc |= {"METASTABLE", "METASTABLE_STUCK", "METASTABLE_LOAD_RECOVERABLE"}
    elif ev:
        acc.add(ev)
    t["accepted"] = sorted(acc)
    return t


def experiments(inv_dir):
    p = os.path.join(inv_dir, "experiments.jsonl")
    if not os.path.exists(p):
        return []
    return [json.loads(l) for l in open(p) if l.strip()]


def main():
    root, meta_dir, out = sys.argv[1], sys.argv[2], sys.argv[3]
    note = sys.argv[sys.argv.index("--note") + 1] if "--note" in sys.argv else ""
    cells = []
    for mp in sorted(glob.glob(os.path.join(meta_dir, "*.json"))):
        meta = load(mp)
        inv = meta.get("investigation_id") or ""
        d = os.path.join(root, inv)
        cell = {k: meta.get(k) for k in ("tag", "target", "method", "llm", "command", "engine_commit")}
        # The launcher passes environment through --env=KEY=VAL pseudo-args;
        # show the command as the equivalent shell line.
        cmd = cell.get("command") or ""
        envs = [w[len("--env="):] for w in cmd.split() if w.startswith("--env=")]
        if envs:
            cell["command"] = " ".join(envs + [w for w in cmd.split() if not w.startswith("--env=")])
        cell["exit_code"] = meta.get("rc")
        cell["wall_s"] = meta.get("wall_s")
        cell["investigation_id"] = inv
        sp = os.path.join(d, "summary.json")
        if not inv or not os.path.exists(sp):
            cell["status"] = "NO_SUMMARY"
            cells.append(cell)
            continue
        s = load(sp)
        tr = truth(meta["target"])
        exps = experiments(d)
        status = s.get("status")
        fh = s.get("finding_hypothesis") or {}
        conf_cls = None
        outs = [o for o in s.get("outcomes", []) if o.get("status") == status]
        # verdict class of the confirming level: majority bad class over the
        # finding's trigger trials
        if status in ("CONFIRMED", "CONFIRMED_UNEXPLAINED"):
            bad = [e["verdict"]["Class"] if "Class" in e["verdict"] else e["verdict"].get("class")
                   for e in exps if e.get("hypothesis_id") == fh.get("id") and e.get("trigger_on")
                   and e.get("kind") in ("trigger", "escalation", "screen")]
            bad = [b for b in bad if b and b not in ("STABLE", "DEGRADED_RECOVERED", "INCONCLUSIVE")]
            if bad:
                conf_cls = max(set(bad), key=bad.count)
        confirmed = status in ("CONFIRMED", "CONFIRMED_UNEXPLAINED")
        found = bool(confirmed and conf_cls in tr["accepted"])
        is_search = meta.get("method") in ("random", "sweep")
        mech = None
        cites = None
        if confirmed and not is_search:
            lines = [(e.get("file"), e.get("line")) for e in fh.get("evidence") or []]
            cites = any(f == tr["file"] and tr["line_start"] <= (l or 0) <= tr["line_end"] for f, l in lines)
            mech = bool(found and fh.get("class") == tr["bug_class"] and cites)
        llm = s.get("llm_totals") or {}
        cell.update({
            "status": status,
            "confirmed": confirmed,
            "verdict_class": conf_cls,
            "expected_verdicts": tr["accepted"],
            "found": found,
            "attributed": status == "CONFIRMED",
            "hypothesis_class": fh.get("class") if confirmed else None,
            "truth_class": tr["bug_class"],
            "class_match": (fh.get("class") == tr["bug_class"]) if confirmed and not is_search else None,
            "cites_truth_range": cites,
            "mechanism_correct": mech,
            "finding_trigger": fh.get("trigger") if confirmed else None,
            "finding_env": fh.get("env") if confirmed else None,
            "candidates": s.get("candidates"),
            "runs_used": s.get("test_runs_used"),
            "run_budget": s.get("run_budget"),
            "runs_to_first_confirmation": s.get("runs_to_first_confirmation") or None,
            "total_trials": s.get("total_trials"),
            "engine_wall_s": s.get("wall_s"),
            "llm_calls": llm.get("calls", s.get("llm_calls")),
            "llm_tokens": llm.get("total_tokens", s.get("llm_tokens")),
            "llm_usd": llm.get("usd", 0.0),
            "model": s.get("model") if meta.get("llm") not in ("none", None) else None,
            "post_model": s.get("post_model") if meta.get("llm") not in ("none", None) else None,
            "suspect_prompt_version": s.get("suspect_prompt_version"),
            "code_access": s.get("code_access"),
            "agent_output": "recorded" if any((c or {}).get("recorded_at") for c in s.get("model_calls") or []) else ("live" if meta.get("llm") == "ollama" else meta.get("llm")),
            "outcomes": [{k: o.get(k) for k in ("hypothesis_id", "class", "source", "status", "reason")} for o in s.get("outcomes", [])],
            "fix": (s.get("fix") or {}).get("status"),
            "verify_accepted": (s.get("verify") or {}).get("accepted"),
            "redline_tuple": s.get("redline_tuple"),
            "finding_path": s.get("finding_path"),
            "replay_path": s.get("replay_path"),
        })
        cells.append(cell)
    doc = {
        "id": "S_engine_detection",
        "updated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
        "note": note,
        "scoring": __doc__.split("Scoring (Section 14.3).")[1].split("usage:")[0].strip(),
        "cells": cells,
    }
    os.makedirs(os.path.dirname(out) or ".", exist_ok=True)
    with open(out, "w") as f:
        json.dump(doc, f, indent=2)
    for c in cells:
        print(f"{c.get('target'):15} {c.get('method'):12} {c.get('llm'):8} {str(c.get('status')):22} found={c.get('found')} mech={c.get('mechanism_correct')} runs={c.get('runs_used')} first={c.get('runs_to_first_confirmation')} wall={c.get('wall_s')} tok={c.get('llm_tokens')}")


if __name__ == "__main__":
    main()
