# Web app screenshots

Every image here is a real capture of `redline serve` at 1440x900 (device
pixel ratio 2) or, for the `narrow-*` files, at 390x844. Nothing on screen is
a fixture: the server reads recorded investigation directories that
`redline run` wrote (copied read-only into a scratch runs directory), and
`results/S1.json` and `results/S4.json` from the repository root. Every number
visible in a screenshot comes from one of those files.

Each screen has a dark and a light variant (`-dark.png`, `-light.png`).

| File | Screen | What it shows |
|---|---|---|
| `start-page-*.png` | `/` | The single input with profile switch, three example chips discovered from `bench/targets`, "Watch a recorded investigation", and below it a recorded retrystorm run playing on the topology: the run at 1.99x of its baseline where goodput falls to 0 within 2 s and stays there. |
| `live-investigation-*.png` | `/investigation/<id>` | A real `redline run` on retrystorm, started from the Start page and streamed over SSE while it was running (Live badge). Phase rail with recorded step durations, runs used of budget, the Case Board card with the hypothesis the local Ollama model wrote (source `team.ollama` in the run log), its cited code and the validator flag "quote not found at this line" where the model's quote did not match the file. |
| `finding-hero-*.png` | `/finding/<id>` | Finding page top: engine headline with the load number linked to the run that measured it, "Not confirmed" status (the judge recorded 0 confirming experiments), and the collapse replay: topology with request particles, the edge node saturating, goodput line with the judge's baseline, trigger and recovery windows as bands. |
| `finding-fix-overlay-*.png` | `/finding/<id>#replay` | Same replay with the fix overlay on: the verify run (fix applied) as a dashed line, with the disclosure that the closest verify run was at 1.42x while the collapse run was at 1.99x, and the measured note that offered load was held constant across all windows. |
| `finding-edgemap-*.png` | `/finding/<id>#edgemap` | A clean-node investigation that recorded `edge_map.json`: every cell is drawn exactly as recorded (all 9 INCONCLUSIVE, hatched), the traced frontier line, and a scatter of every measured run by load and tail goodput. |
| `finding-mechanism-*.png` | `/finding/<id>#mechanism` | Hypothesis text and falsifier, both cited code excerpts reconstructed pre-fix by reversing `fix.patch`, and the judge's baseline verdict with each metric next to its threshold. |
| `finding-fix-*.png` | `/finding/<id>#fix` | `fix.patch` as a diff, a before and after table built from measured runs per load level ("not measured" where no verify run exists), and `verify.json` as recorded, with a flag that its EdgePoint equals the trace minimum plus 0.5 and is not a measured re-trace. |
| `bench-dotplot-*.png` | `/bench` | `results/S1.json` as a targets by methods dot plot. Cells that ended in under 5 s (no investigation ran) are dashed and not counted; the one filled dot is a single-agent false positive on the clean-py control. |
| `bench-cores-*.png` | `/bench` (bottom) | `results/S4.json`: mailgate goodput by CPU cores and load. |
| `replay-empty-*.png` | `/replay` | Replay mode with no backend: drop zone and the bundles shipped as static files in the build. |
| `replay-loaded-*.png` | `/replay?src=/bundles/...` | A shipped bundle loaded from a static file and playing. |
| `narrow-start-dark.png`, `narrow-finding-*.png`, `narrow-investigation-dark.png` | 390 px wide | The topology turns vertical, band labels shorten, controls wrap. |

## How to reproduce

```sh
pnpm --prefix web install --prefer-offline && pnpm --prefix web build
go build -o /tmp/rl-web2/redline ./cmd/redline
go build -o /tmp/rl-web2/rl-load ./cmd/rl-load
/tmp/rl-web2/redline serve --port 7091 --runs-dir <runs dir> --root-dir <repo>
```

Open the URLs in the table. The investigation ids used were
`inv_20261130092945_46346` (retrystorm, recorded), `inv_20261130123236_44023`
(clean-node, with an edge map) and `inv_20261130132434_74150` (retrystorm,
live run started from the Start page). `/lab/perf?particles=200` is the frame
rate harness behind `results/S_web_perf.json`.

## Honest limits visible in these images

- No finding on disk is confirmed by the judge, so every finding page says
  "Not confirmed". The UI shows what was measured, not the engine headline as
  fact.
- Per-tier metrics are not recorded; inner topology edges carry the
  end-to-end completion rate and are not labelled with a number.
- The engine runs each experiment as one constant-rate rl-load invocation, so
  the trigger and recovery bands are the judge's windows, not a change in
  load. The replay says so in its measured note.
