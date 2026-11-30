<!-- inputs: viewport_w=1440, viewport_h=900 -->

# Redline demo (three minutes)

This is the script for the video and for walking an interviewer through Redline. The script holds no literal results. Every number I say out loud is read from a results file at recording time; the placeholders below name the file and field. If a field is missing or a study is pending, I say "pending" and move on. I do not round up, and I do not say a number I cannot point to.

## Before recording

1. `make build`
2. Pick a recorded `mailgate` investigation directory (from `redline run bench/targets/mailgate --export-scenarios .redline/scenarios.yaml`). Prefer one whose `finding.json` status is CONFIRMED. If none is confirmed, the finding page will say "Not confirmed", and I say that on camera instead of cutting it.
3. `./bin/redline serve --runs-dir <runs dir>` and open the start page at 1440 by 900, dark theme.
4. Open `results/S4.json` and, once it exists, `results/S1.json` in an editor off screen, so I read numbers from the files.

## Script

| time | screen | what I do and say |
|---|---|---|
| 0:00 | Start page (`/`) | Paste `bench/targets/mailgate`. "This is a toy mail gateway with the same failure shape as the one described in Microsoft's public report for the Nov 12 outage. It is not Microsoft's system." |
| 0:20 | Investigation page (`/investigation/<id>`), left side | The topology appears, particles flow, the goodput line is steady. "Redline built it, put the gateway behind its own load balancer, and is driving open-loop traffic, so a slow service cannot slow the load down." |
| 0:40 | Investigation page, Case Board on the right | Point at the lock card: its one-line claim and the cited code line. "A local model read the code and named a suspect. It cites the file and line, and Redline checks the quote is really there." |
| 1:00 | Investigation page, then Finding page `#replay` | Skip ahead through testing (recorded). The card turns to the judge's status. On the collapse replay: trigger band on, trigger band off, and the goodput line staying flat after the trigger ends. "That flat line after the trigger is gone is the metastable signature. The judge, not the model, made this call." |
| 1:40 | Finding page `#edgemap`, then the core study at the bottom of `/bench` | The core-count story, read from `results/S4.json`: goodput at 8 cores at `rows[cores=8].goodput_1_0x` and `rows[cores=8].goodput_1_4x`, versus 2 cores at the same loads (`rows[cores=2]`). Then the traced redline tuple from the run's `edge_trace.json`. If S4 has not been re-run on the current protocol, I say "first measurement, re-run pending". |
| 2:10 | Finding page `#fix` | The diff from `fix.patch`, then the fix overlay on the replay. Read `verify.json`: accepted or rejected, and the reason as written. If the fix was rejected, I say so. |
| 2:35 | Bench page (`/bench`) | "Here is how often each method found planted bugs, and what it cost." Read recall per method and the false positives on controls from `results/S1.json`. Close with what the agents did and did not add, from the same file. If `results/S1.json` does not exist yet, I say the benchmark is pending and show nothing as a result. |
| 2:55 | Finding page footer | "Everything you saw ran locally. Model spend was zero dollars." |

## If something is not ready

- **No confirmed mailgate finding.** Use the recorded `retrystorm` bundle in replay mode (`/replay`, choose a shipped bundle). It needs no backend. Say what it is: a recorded run, with its verdict as recorded.
- **Live run too slow.** The script already uses a recorded run from 1:00 on. Never speed up or edit a replay's timeline.
- **A number differs from an earlier take.** Use the number in the file today.

## What not to say

- That Redline reproduces Microsoft's systems, or that I know anything about them beyond the public report.
- That the agents beat plain search, unless `results/S1.json` shows it.
- That a finding in third-party code is a real bug. It is a candidate until the maintainers confirm.
