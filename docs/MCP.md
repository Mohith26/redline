# Redline MCP server

`redline mcp` speaks the Model Context Protocol over stdio (newline-delimited JSON-RPC). It exposes five tools:

| tool | what it does |
|---|---|
| `redline_start(target, profile, budget)` | starts a detached `redline run <target> --profile <profile> --budget runs=N,tokens=M` and returns its investigation id |
| `redline_status(investigation_id)` | orchestrator state, last events, finding ids, read from `<runs-dir>/<id>/state.db` |
| `redline_findings(investigation_id)` | the finding JSON files the run wrote |
| `redline_replay_url(finding_id)` | a `file://` URL for the finding's replay bundle |
| `redline_check(scenarios_path)` | runs `redline check` and returns pass or fail plus the markdown summary |

URL targets go through the same rules as the CLI (see SAFETY.md): `redline_start` refuses an `https://` target unless `ownership_token` matches the DNS TXT record `_redline-challenge.<host>` or `https://<host>/.well-known/redline-challenge.txt`, and `max_rps` above 50 needs `i_own_this`. A proven URL target starts `redline run <url> --ownership-token <token>` (plus `--max-rps` and `--i-own-this` when given), which verifies ownership again and runs traffic-only load steps through `rl-load --url-mode`, so the 50 RPS default cap, the 15 minute limit, and the abort after 30 s of more than 50% errors all apply.

`budget` is passed to `redline run --budget`. It accepts an integer (experiment runs), an object `{"runs": 20, "tokens": 200000}`, or the CLI string form `"runs=20,tokens=200000"`; `budget_runs` and `budget_tokens` are aliases. The run records the budget on its investigation row and writes the limits and the amount used to `<runs-dir>/<id>/budget.json`.

## Setup

Build both binaries into the same directory (`redline check` and `redline run` look for `rl-load` next to the `redline` binary):

```sh
go build -o bin/redline ./cmd/redline
go build -o bin/rl-load ./cmd/rl-load
```

Use absolute paths in the configs below; replace `/ABS/PATH/redline` with your checkout. Pass absolute target directories to `redline_start` too, because the server's working directory depends on the client.

## Claude Code

Save as `.mcp.json` in the repo root (project scope), or run `claude mcp add redline -- /ABS/PATH/redline/bin/redline mcp --runs-dir /ABS/PATH/redline/runs`:

```json
{
  "mcpServers": {
    "redline": {
      "command": "/ABS/PATH/redline/bin/redline",
      "args": ["mcp", "--runs-dir", "/ABS/PATH/redline/runs", "--llm", "ollama"]
    }
  }
}
```

## Claude Desktop

Add the same block to `~/Library/Application Support/Claude/claude_desktop_config.json` (macOS):

```json
{
  "mcpServers": {
    "redline": {
      "command": "/ABS/PATH/redline/bin/redline",
      "args": ["mcp", "--runs-dir", "/ABS/PATH/redline/runs", "--llm", "ollama"]
    }
  }
}
```

## How this is tested

`cmd/redline/mcp_test.go` builds the binaries and drives `redline mcp` with a stdio JSON-RPC client: `initialize`, `tools/list`, status, findings and replay URL against a recorded retrystorm run (`cmd/redline/testdata/mcp-runs`), `redline_check` against a local HTTP target, and `redline_start` against a target that cannot boot (a real detached run that reports its id and ends FAILED). `TestMCPDocConfig` parses every JSON config block in this file, launches the configured command and args (with `/ABS/PATH/redline` pointed at a temporary build), and completes the `initialize` and `tools/list` handshake.
