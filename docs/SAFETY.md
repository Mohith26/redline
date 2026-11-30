<!-- inputs: url_default_rps=50, url_max_rps=500, url_time_cap_min=15, url_abort_err_pct=50, url_abort_window_s=30, section_count=4, section_3=3 -->

# Redline Safety Model

## 1. What Redline touches

Redline only interacts with containers it creates. Every container, network, and volume Redline manages carries one of:

- `redline.investigation=<id>` for per-run resources
- `redline.managed=true` for shared tooling (rl-lb images, toxiproxy pulls)
- a name prefixed with `rl-`

The reaper filters by these labels; `docker system prune` is never issued without a `--filter label=redline...` scope. Containers Redline did not create are never stopped, removed, or restarted.

<!-- inputs: section_2=2 -->

## 2. URL mode requires proof of ownership

`redline run https://example.com` is refused until ownership is proven by either:

- a DNS TXT record `_redline-challenge.<host>` containing a token Redline generated for this investigation, or
- a file at `https://<host>/.well-known/redline-challenge.txt` containing the same token.

URL mode applies only traffic levers. No infrastructure manipulation.

Hard caps: default max 50 RPS, up to 500 RPS with `--i-own-this --max-rps N`. Max 15 minutes total. Auto-abort at 50% error rate for 30 s.

## 3. Secrets

Redline reads keys from environment variables only. API keys never land in cassettes or logs: `internal/llm.Redact` strips key-shaped strings (OpenAI, Anthropic, GitHub, AWS, Google) with `[REDACTED]`. Cassette saves refuse if a key leaked into a prompt.

## 4. No posting, no publishing

Redline never files issues, PRs, or messages. Mohith publishes findings himself.
