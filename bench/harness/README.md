# bench/harness

The bench driver, scoring, zoo validation and the S4 core study.

| File | What |
|---|---|
| runner.go | S1 driver: one `redline run` child per (target, method, seed) cell, sandbox slots, resume, lock, timeout, status |
| score.go | Section 14.3 scoring against `truth.yaml` (Found, mechanism correct, false positives). The only S1 code that reads the answer key, and only after the child exits |
| zoo_validate*.go | Section 14.1 zoo validation on the Section 7.2 fleet (ZOO workstream) |
| s4_cores_test.go | Study S4 on the fleet (build tag `s4cores`, run by scripts/s4_mailgate_cores.sh) |
| harness.go | target.yaml parser used by older callers |

## Running S1

```
scripts/s1_launch_detached.sh            # detached, resumable, logs to runs/s1.log
go run ./cmd/redline bench status         # progress from results/S1.json only
touch results/S1.json.stop                # graceful stop: running cells finish, no new ones start
```

`redline bench` flags: `--group 'targets|methods|seeds'` (repeatable; targets may be `all`, `bugs`, `controls` or a list), `--parallel N`, `--timeout`, `--budget-runs`, `--agent-llm ollama|cassette`, `--require-validated results/zoo_validation.json`, `--run-arg` (passed to every `redline run`), `--max-wall`.

Per cell the driver:

1. acquires a machine sandbox slot (`slot.sh acquire`), heartbeats it every 5 min, releases it when the child exits;
2. runs `redline run <target> --profile fast --method <m> --llm <none|ollama> --seed <s> --budget-runs 30 --detect-only --runs-dir <cell dir>` from a binary it built for the current engine tree;
3. on timeout sends SIGTERM (the engine reaps its containers), then SIGKILL, then removes anything labeled `redline.investigation=<id>`;
4. reads `<cell dir>/<investigation>/summary.json` and the finding, scores it against `truth.yaml`, and writes the cell.

Each cell records: investigation_id, runs_dir, engine_commit, engine_tree, target_tree, method, seed, model, llm path (no model, live Ollama with a recorded cassette and its sha256, or cassette replay), trial verdicts, finding status, found, mechanism_correct (null for M0/M1), false positives, runs used, runs to first confirmation, wall time, tokens, USD (0, local only), slot and slot wait, rl-lb image id.

Resume key: target, method, seed, engine tree (cmd, internal, configs, schemas, go.mod, go.sum, excluding cmd/redline/bench.go), target tree, profile, budget, llm mode, detect-only, extra args. Finished cells (done or timeout) with the same key are skipped; errored cells are retried; a newer finished cell for the same (target, method, seed) moves the older one to `superseded_cells`.

## Methods (Section 12.1)

`random` (M0), `sweep` (M1), `single_agent` (M2), `team` (M3), plus `extractor`, a labeled deterministic baseline that is not one of the four arms. M2 and M3 call local Ollama (`--llm ollama`), and the engine records every call to `<runs_dir>/<investigation>/cassette.json`.

## Exclusion rule (Section 14.1)

The engine copies the target into its own worktree without `truth.yaml`; cmd/ and internal/ may not reference it (internal/integrity). Scoring reads it here, after the run.
