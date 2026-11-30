<!-- inputs: url_default_rps=50, url_max_rps=500, url_time_cap_min=15, url_abort_err=50%, url_abort_window_s=30, guard_slack_mult=1.5, guard_slack_add=10, token_bytes=24, token_min_chars=16, dns_timeout_s=5, http_timeout_s=10 -->

# Redline safety model

Redline starts containers, kills them, throttles their CPU, and floods them with traffic. That is fine on things it built itself and not fine anywhere else. These are the rules the code enforces, with the file for each.

## Sandbox isolation

- **Only its own containers.** Every network and container Redline creates carries the labels `redline.investigation=<id>` and `redline.managed=true`, and container names start with `rl-` (`internal/sandbox/sandbox.go`). For compose targets, the engine's compose override adds the same labels to every service, including `rl-lb` (`cmd/redline/fleet.go`, `internal/sandbox/compose.go`). The `rl-lb` image Redline builds is labeled `redline.managed=true`.
- **Internal network.** The investigation network is created with `--internal` (for compose targets, the project network is `internal: true`), so target containers can reach each other but have no route to the internet. A target can opt out only with `egress: true` in its own `target.yaml`.
- **Loopback-only ports.** Docker cannot publish ports from a container that sits only on an internal network. So the one ingress container (`rl-lb`) also joins a small ingress bridge, and its published ports bind to `127.0.0.1` only. Nothing is exposed beyond the machine.
- **Label-scoped cleanup.** On exit, success or failure, `redline run` calls `sandbox.Reap` (`internal/sandbox/reaper.go`). It lists containers and networks with `--filter label=redline.investigation=<id>` and removes only those. It refuses an empty investigation id. It never runs an unscoped `docker system prune` or any prune without a Redline label filter. `--keep-containers` skips the reap for debugging and says so.
- **Levers act on the fleet only.** Every lever in `internal/levers` targets containers from the investigation's own fleet map. A lever that names a service outside the fleet is skipped with a reason, not guessed (`skipReason` in `cmd/redline/protocol.go`).
- **Answer keys stay out.** The investigation works on a copy of the target that excludes `truth.yaml` and calibration notes (`isAnswerKey` in `cmd/redline/run.go`). The agents read only source files. `internal/integrity` fails the tests if engine code references a zoo target name or `truth.yaml`.

## URL mode: ownership proof and hard caps

URL mode is for a service you run somewhere else. It applies traffic only. It is never used by the default build or the benchmark.

- **`redline run` refuses URLs today.** Any `http://` or `https://` target is refused with a message that URL mode is not wired into the investigation pipeline (`cmd/redline/run.go`). The guard rails below exist in `internal/safety` and are enforced by `rl-load --url-mode` and by the MCP server's `redline_start`.
- **Ownership proof first** (`VerifyOwnership` in `internal/safety/safety.go`). Redline generates a random token for the investigation (`NewChallengeToken`, 24 random bytes). You prove you own the host with either a DNS TXT record `_redline-challenge.<host>` or a file at `https://<host>/.well-known/redline-challenge.txt` that contains exactly that token. The comparison is constant-time. A redirect, a non-200 status, or any other content is a refusal. Without proof, not one request is sent.
- **Traffic levers only.** `TrafficLever` allows L1 load, L10 mix shift, and L11 client retry policy. Every infrastructure lever is refused.
- **Rate cap.** 50 RPS by default. Up to 500 RPS only with both `--i-own-this` and `--max-rps N` (`ResolveLimits`). The configured rate is clamped to the cap, and a plan above it is refused before it starts (`CheckPlan`).
- **Time cap.** 15 minutes total.
- **Runtime guard** (`Guard.Observe`, fed once per second). The run aborts if the error rate stays above 50% for 30 consecutive seconds, if the total time passes the cap, or if the observed rate goes above 1.5 x the cap plus 10 in one second (slack for Poisson variation only; the rate itself is clamped separately). Once tripped, the guard stays tripped.

## No paid APIs

- The default provider is a local Ollama model. The cassette provider replays recorded responses and makes no network call.
- The Anthropic and OpenAI providers exist in `internal/llm`, but `llm.New` refuses them unless `AllowPaid` is set and a key is present. Nothing in `cmd/` sets `AllowPaid`, so `--llm anthropic` or `--llm openai` fails with "provider disabled (no approved spend cap)".
- The agent budget (`internal/agents/agents.go`) caps tokens per investigation. A dollar cap exists in the same type and is 0 for local models.

## Secrets

- Keys would be read from environment variables only. None are needed for anything in this repo.
- `internal/llm/redact.go` recognizes key shapes (OpenAI, Anthropic, GitHub, Google, AWS, and `password=` or `token=` style pairs).
- Before any suspect-agent call, `Runner.Call` refuses to send a prompt that contains a key-shaped string, so repository secrets do not reach the model or the cassette.
- Two gaps, stated plainly: the Fixer agent's call (`internal/agents/fixer_agent.go`) does not run the same secret check before sending file contents, and cassette writes do not run `Redact` on prompts or responses. Both are on the fix list.

## What Redline never does

- Never touches a container, network, volume, or image that it did not create and label.
- Never runs an unscoped prune.
- Never sends traffic to a host without ownership proof, and never applies an infrastructure lever outside its own sandbox.
- Never calls a paid model API, and never upgrades or bills anything.
- Never pushes a patch, opens a PR, files an issue, or posts a comment. `redline check` prints a markdown summary; posting it is up to you.
- Never treats a finding in third-party software as confirmed by its maintainers. Those stay candidate findings.
