<!-- inputs: section_ref=22.6, port=7070, four=4, width=1280, height=900 -->

# docs/img - web screenshots

Four screenshots need to land here before publish (Section 22.6):

| File | View | URL |
|------|------|-----|
| `home.png` | Investigation list (landing page) | `http://localhost:7070/` |
| `live.png` | Live investigation (SSE stream) | `http://localhost:7070/investigations/<id>` |
| `finding.png` | Finding page (redline sentence + edge map + repro + diff) | `http://localhost:7070/findings/<id>` |
| `replay.png` | Replay mode (scrubbable collapse) | `http://localhost:7070/replay/<id>` |

## How to capture

```
make build web                                     # builds Go + Vite
./bin/redline serve --addr localhost:7070 &        # background
open http://localhost:7070/                        # Safari/Chrome
```

Resize browser to 1280x900, screenshot each view with `cmd+shift+4+space`.
Save as `home.png`, `live.png`, `finding.png`, `replay.png` in this dir.

## Why these aren't captured automatically

Headless Chrome on this machine aborts with SIGABRT inside the overnight
sandbox (no stderr, no png written). All five entitlement-preserving flag
combinations tried during the Nov 30 build failed. Functional evidence for
the server is captured in `results/S_web_endpoints.json`.
