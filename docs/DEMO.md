<!-- inputs: default_port=7070, viewport_w=1440, viewport_h=900 -->

# How to demo Redline

Three demos, from cheapest to most real. The first needs no Docker and no model, so it always works. Every number I say out loud comes from a file on screen or in `results/`; if a field is missing, I say "pending".

## Setup (once)

```sh
git clone https://github.com/Mohith26/redline.git && cd redline
make build
./bin/redline --help
```

## (a) Offline demo: recorded investigations, no backend work

```sh
./bin/redline serve                  # http://127.0.0.1:7070
```

Open these in a browser at 1440 by 900. Each is a real recorded investigation; its numbers and caveats are in `results/S_engine_detection.json`.

| what | URL | what it shows |
|---|---|---|
| timeoutcascade, agent team | `http://127.0.0.1:7070/demo/inv_20261201025720_23895` | full chain: hypotheses, CONFIRMED, edge trace and edge map, Fixer patch, VERIFY ACCEPTED. Caveat: the accepted patch removes a capacity cap, and the confirmed mechanism is not the planted one |
| its finding page | `http://127.0.0.1:7070/demo/inv_20261201025720_23895/finding` | the hypothesis card, edge, `fix.patch`, and the verify result |
| mailgate, agent team | `http://127.0.0.1:7070/demo/inv_20261201030519_31364` | the planted lock bug confirmed with the correct mechanism class (CONFIRMED_UNEXPLAINED), refuted alternatives, and a Fixer patch that VERIFY REJECTED |
| its finding page | `http://127.0.0.1:7070/demo/inv_20261201030519_31364/finding` | |
| sinkhole, sweep search | `http://127.0.0.1:7070/demo/inv_20261130223029_52897` | a collapse that recovered, found by search with no model (CONFIRMED_UNEXPLAINED) |
| its finding page | `http://127.0.0.1:7070/demo/inv_20261130223029_52897/finding` | |
| replay mode (load any shipped bundle) | `http://127.0.0.1:7070/replay` | |

`/demo/<id>` plays a static pack from `web/public/bundles/<id>/pack.json.gz`, built into the binary, so it works on any machine. The start page links the same packs (`web/public/bundles/index.json`). Bundles also read in the terminal:

```sh
./bin/redline replay web/public/bundles/inv_20261130223029_52897/005-screen.replay.json.gz
```

What to point at: the topology with replicas greying out when a lever hits them, the trigger band on the goodput line, the line after the band (recovered, or flat), and the trial list on the finding page with each trial's verdict.

## (b) Live run on sinkhole (needs Docker)

`sinkhole` is the fastest demo target: least-connections balancing sends most traffic to a replica that fails fast while it restarts.

```sh
# terminal 1: the web app, reading the same runs directory
./bin/redline serve --runs-dir runs

# terminal 2: the investigation (Docker, roughly 15 to 30 minutes, not timed)
./bin/redline run bench/targets/sinkhole --method sweep --profile fast --runs-dir runs
```

<!-- inputs: run_minutes_estimate_low=15, run_minutes_estimate_high=30 -->

The run prints `redline: investigation=<id>`. Open `http://127.0.0.1:7070/investigation/<id>` to watch it live over SSE, then `/finding/<id>` when it ends. You can also start a run from the start page when `serve` has `--runs-dir`.

To show the agent team without depending on a live model, reuse the recorded `qwen2.5:7b` hypotheses. On sinkhole the team found nothing within its run budget in the recorded attempt (`results/S_engine_detection.json`), so for a live team demo use mailgate or timeoutcascade, and expect a run of hours rather than minutes:

```sh
REDLINE_HYPOTHESES_CACHE=cassettes/hypotheses \
  ./bin/redline run bench/targets/mailgate --method team --profile fast --runs-dir runs
```

If the host is busy, trials wait for the load average to drop (`REDLINE_MAX_HOST_LOAD`, default 12) and a trial the host still spoils is INCONCLUSIVE and replaced. That is the judge doing its job, not a hang.

## (c) The CI gate: `redline check`

`redline check` reruns the repro and the edge probe that a confirmed run exported, and fails closed. The repo ships **no** exported scenarios file: `redline check` with no `.redline/scenarios.yaml` fails, which is the intended fail-closed behavior. You create one with `redline run --export-scenarios <path>`, which writes the file only when the run confirms a finding.

This is the sequence recorded in `results/S_check_mailgate.json`, on a scratch copy so the repo stays clean:

```sh
REPO=$PWD; R=$REPO/bin/redline; J="--judge-config $REPO/configs/judge.yaml"
rm -rf /tmp/mg && cp -R bench/targets/mailgate /tmp/mg
$R run /tmp/mg --method extractor --profile fast --runs-dir runs \
  --export-scenarios /tmp/mg/.redline/scenarios.yaml

# the hand-written fix used in the recorded check
python3 -c "import json;print(json.load(open('results/S_check_mailgate.json'))['developer_fix']['patch'])" > /tmp/mg-fix.patch

cd /tmp/mg
$R check $J                 # unchanged code: PASS (the bug reproduces as recorded)
patch -p1 < /tmp/mg-fix.patch
$R check $J --update        # record the fixed verdicts
$R check $J                 # fixed code: PASS
patch -R -p1 < /tmp/mg-fix.patch
$R check $J                 # fix reverted: FAIL
```

The run needs a confirmed finding to export anything; if it ends UNRESOLVED, say so and use the recorded result file instead. The scenario that recorded run exported is reproduced in the `exported_scenarios` field of `results/S_check_mailgate.json`. The fix is hand-written because the Fixer's patch on that earlier run crashed the service. In the recorded run the reverted check failed closed on an INCONCLUSIVE rerun rather than on a clean "verdict worsened"; say that too.

## A three-minute walkthrough

1. Start page: "Load tests pass, then production falls over under a mix of conditions and stays down after the trigger is gone. Redline searches for that on the real service."
2. `/demo/inv_20261130223029_52897`: the fleet behind Redline's own balancer, open-loop traffic, a trigger band, and the goodput line. "The judge, not a model, decides the verdict, from goodput alone, with repeats and a control run that has the trigger off. Sweep search found this one with no model, so it carries no mechanism, and the page says so."
3. `/demo/inv_20261201030519_31364/finding`: "Here the agent team read the code, named a mutex held across a network call, and that hypothesis confirmed; three other hypotheses were refuted. The Fixer's patch was rejected: verify reran it and the gateway crash-looped."
4. `/demo/inv_20261201025720_23895/finding`: the edge, the patch, and `verify.json`. "Verify accepted this patch: zero of three repeats bad and the edge moved. But read the patch: it removes the concurrency cap. It passes my rule and it is not a real fix, and the mechanism the agents confirmed is not the bug I planted. That is why the benchmark matters."
5. Close with the status box from the README: what works, and that the benchmark comparing agents to plain search has not run yet.

## What not to say

- That Redline reproduces Microsoft's systems. `mailgate` is a toy service with the same failure shape as the one described in Microsoft's public report.
- That the agents beat plain search. There is no measurement yet.
- That an agent fix is production quality. The only accepted one removes a capacity cap.
- That a candidate in third-party code is a real bug.
- Any number not in a file you can point to.
