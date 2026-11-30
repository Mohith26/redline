# Screenshots to capture for the Section 17 product bar

Each shot below is driven by the web app under `redline serve`. Grab them
at 1440x900 (retina), dark theme, with the browser dev-tools closed.

## Preconditions

1. Build the binary with a fresh web bundle:

   ```sh
   cd /path/to/redline
   pnpm --prefix web build
   go build -o bin/redline ./cmd/redline
   ```

2. Start the server on 7076 (or any free port) with a runs dir and
   repository root passed in so the Bench page and the Start page
   example chips can read from disk:

   ```sh
   ./bin/redline serve --port 7076 --runs-dir runs/ --root-dir .
   ```

3. Confirm the API is up:

   ```sh
   curl -s http://127.0.0.1:7076/healthz
   curl -s http://127.0.0.1:7076/api/examples | head -c 200
   ```

4. (Optional, for a non-empty bench dot plot) the server reads
   `results/S1.json` from the repo root. If that file is missing it
   automatically falls back to `results/superseded/S1.json.premature-1`
   so the page always has at least a few cells to render.

## Shots

| # | URL | Notes |
|---|---|---|
| 1 | `http://127.0.0.1:7076/` | Start page. Wait ~500 ms for the three example chips (served by `/api/examples`) to appear before snapping. |
| 2 | `http://127.0.0.1:7076/investigation/demo` | Live investigation. Phase rail animates every ~200 ms; capture after the Suspect or Test phase lights up (about 5-10 s in). Click a replica node once so the NodeInspector panel is visible. |
| 3 | `http://127.0.0.1:7076/investigation/demo` (variant) | Scroll the Case Board slightly so all four hypothesis cards (one in each state) are in frame. |
| 4 | `http://127.0.0.1:7076/finding/demo` | Finding page, top of article. The collapse replay loop plays in the hero; capture while goodput is visibly collapsed (around frame 15 of 30). |
| 5 | `http://127.0.0.1:7076/finding/demo#fix` | Scroll to the `fix` section so the diff viewer and before/after table are both visible. |
| 6 | `http://127.0.0.1:7076/finding/demo#edgemap` | Edge map region plot with the crosshair at load 1.4x, capacity_loss 2. |
| 7 | `http://127.0.0.1:7076/bench` | Bench page. Summary cards up top, dot plot below. |
| 8 | `http://127.0.0.1:7076/replay` | Empty replay page with the drop zone centred. |
| 9 | `http://127.0.0.1:7076/replay/demo` | Replay page with the demo bundle loaded, around frame 18 (goodput collapsed, trigger band half-done). |

## Light-theme variants

Toggle `localStorage['redline-theme'] = 'light'` in the dev-tools console
and reload before capturing shots 1, 2, 4 and 7 again. The CSS variables
flip over cleanly; the only screen that needs extra care is the Finding
page, where the edge map swatches change colour.

## File naming

Save under `docs/img/` with the names

```
start-page.png
live-investigation.png
case-board.png
finding-hero.png
finding-fix.png
finding-edgemap.png
bench-dotplot.png
replay-empty.png
replay-loaded.png
```

so the manual screenshot README in `docs/img/README.md` can reference
them without rename.

## Why this is manual

The W0 overnight sandbox cannot run headless Chrome reliably on macOS
(see `results/S_web_endpoints.json` for the SIGABRT evidence). Every
page here renders deterministically from the embedded fixtures, so a
human with a browser is the simplest path to final art.
