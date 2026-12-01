# Web app screenshots

Every image here is a real capture of the static GitHub Pages build
(`pnpm --prefix web build:pages`, served from `web/dist-pages` under
`/redline/` by `python3 -m http.server`) at 1440x900 (device pixel ratio 2)
or, for the `narrow-*` files, at 390x844. The pages read the recorded demo
packs in `web/public/bundles` with no API; `/demo/<id>` and
`/demo/<id>/finding` render the same components `redline serve` uses for
`/investigation/<id>` and `/finding/<id>`. Every number visible comes from
those records.

The look follows mohithgajjela.com: Geist, warm neutrals, hairline
dividers, and one orange accent kept for the trigger band, failing requests,
saturated nodes, and confirmed results.

Each screen has a dark and a light variant (`-dark.png`, `-light.png`).

## The three demo investigations

| Target | Investigation | Method | Status | Fix |
|---|---|---|---|---|
| timeoutcascade | `inv_20261201025720_23895` | team, qwen2.5:7b hypotheses | CONFIRMED | accepted by VERIFY after a re-trace |
| mailgate | `inv_20261201030519_31364` | team | CONFIRMED_UNEXPLAINED | rejected by VERIFY |
| sinkhole | `inv_20261130223029_52897` | sweep, `--detect-only` | CONFIRMED_UNEXPLAINED | none (detect only) |

All three are shipped as static packs in `web/public/bundles/<id>/` (about
1.0 MB together, no frames downsampled) and listed in
`web/public/bundles/index.json` and `results/web_demo_bundles.json`.

## Files

| File | Screen | What it shows |
|---|---|---|
| `start-page-*.png` | `/` | Landing page: what Redline does and that it is a v0.1.0 MVP, the three recorded investigations as cards (goodput of each key run with its trigger band, one honest sentence, method and trial count from the pack), then "How it works" and "What v0.1.0 does not do yet" further down. In the static build the "Run it on a service" section says it runs locally; `redline serve` shows the start form there. |
| `demo-investigation-*.png` | `/demo/inv_20261201025720_23895` | The recorded timeoutcascade investigation replayed at 24x: phase rail, trial 3 (an L1 surge at 1.48x measured load) with the replicas saturated and failing requests drawn in the accent, and the Case Board card the model wrote, with the cited code from the pre-fix original. |
| `finding-hero-*.png` | `/demo/inv_20261201025720_23895/finding` | Finding top: one meta line (target, "confirmed by the judge", the class as the agent named it, method, "fix accepted by VERIFY", date), the engine headline with linked numbers, and the collapse replay of trial 3. |
| `finding-trials-*.png` | `#trials` | Every trial with its verdict, measured load, lever-timed trigger band and lowest goodput; confirming trials have an accent edge. |
| `finding-edgemap-*.png` | `#edgemap` | The edge trace per lever and the recorded 3x3 edge map (duration by load), next to every measured run. |
| `finding-mechanism-*.png` | `#mechanism` | Hypothesis paragraph, falsifier, the cited lines from `fix.orig` (one citation's quote is not on its cited line, and the page says so), and the judge on trial 3 with its signal check. |
| `finding-fix-*.png` | `#fix` | The accepted timeoutcascade fix: the VERIFY scope caveat above the diff, the fixer rationale, VERIFY with 0 bad of 3 repeats, the re-trace on duration (edge 11 to 87.5), and baseline before and after. |
| `finding-fix-overlay-*.png` | `?fix=1`, `#replay` | The collapse replay of trial 3 with the fix overlay (verify trial 33, dashed). |
| `finding-fix-rejected-*.png` | `/demo/inv_20261201030519_31364/finding#fix` | The rejected mailgate fix: diff, three fixer attempts, VERIFY "bad verdict still in 1 of 1 repeats" (it stops at the first bad repeat; 3 planned). |
| `finding-detect-only-*.png` | `/demo/inv_20261130223029_52897/finding` | sinkhole from a `--detect-only` sweep: "no mechanism named (sweep)", "detect only, no fix", a headline assembled from trial records, and trial 5 under the L9 restart wave. |
| `replay-empty-*.png` | `/replay` | Replay mode with no backend: drop zone and the three bundles shipped with the build. |
| `replay-loaded-*.png` | `/replay?src=bundles/...` | timeoutcascade trial 3 from its static bundle, during the surge. |
| `bench-cores-*.png` | `/bench` | No S1 matrix yet (the page says so and claims no detection rate), and the S4 cores study from `results/S4.json`. |
| `narrow-start-*.png`, `narrow-demo-*.png`, `narrow-finding-*.png` | 390 px wide | Single column; the topology turns vertical and the 6-replica layer becomes numbered cards. |
| `live-investigation-*.png` | `/investigation/inv_20261130235147_65016` | Not recaptured: an older capture in the previous visual style, of a sinkhole `team` run while TEST was running. Live runs need Docker and `redline serve`. |
| `bench-dotplot-*.png` | `/bench` | Not recaptured, previous visual style: there is no `results/S1.json`, so there is no dot plot to show. |

## How to reproduce

The images above:

```sh
pnpm --prefix web install --prefer-offline && pnpm --prefix web build:pages
mkdir -p /tmp/pages && ln -sfn "$PWD/web/dist-pages" /tmp/pages/redline
cd /tmp/pages && python3 -m http.server 8765   # open http://127.0.0.1:8765/redline/
```

The demo packs themselves were exported from the run directories with:

```sh
pnpm --prefix web install --prefer-offline && pnpm --prefix web build
go build -o /tmp/rl-web4/redline ./cmd/redline
# scratch copy of the three run directories, without the .rec raw logs
mkdir -p /tmp/rl-web4/runs && for i in inv_20261201025720_23895 inv_20261201030519_31364 inv_20261130223029_52897; do
  rsync -a --exclude '*.rec' /tmp/rl-detect/runs/$i /tmp/rl-web4/runs/; done
go run ./internal/api/exportdemo -runs-dir /tmp/rl-web4/runs \
  -inv inv_20261201025720_23895,inv_20261201030519_31364,inv_20261130223029_52897 \
  -out web/public/bundles -results results/web_demo_bundles.json
/tmp/rl-web4/redline serve --port 7465 --runs-dir /tmp/rl-web4/runs --root-dir .
```

`/demo/<id>` and `/demo/<id>/finding` need no runs directory: they read the
packs built into the binary.

## Honest limits visible in these images

- The accepted timeoutcascade patch hands every request over the slot limit
  an already-resolved promise, so it proceeds at once: it removes the
  capacity cap on the back-end slot pool. It is not a change to retry or
  timeout handling, and the class the agent named
  (pools queues) is shown as the agent named it; the UI does not compare it
  with any planted answer. VERIFY only checks that the recorded failure stops
  reproducing and that the edge moved, and the page says that above the diff.
- timeoutcascade and mailgate were resumed for later FIX and VERIFY rounds
  (`--redo-from`). Verify trials from earlier rounds (timeoutcascade 25 to 30,
  mailgate 50 to 54) ran against a different patch; they are marked "earlier
  fix round" in the trial list and are not counted in the before and after
  table or used for the fix overlay. The run count exceeds the 30-run budget
  for the same reason, and the agent ledger holds only the last resume's
  model calls.
- The mailgate headline is the engine's sentence as written ("2 of 1
  replicas"); the web app does not rewrite it.
- Replica greying uses rl-lb's per-upstream counts during the lever window;
  per-replica CPU is not drawn.
