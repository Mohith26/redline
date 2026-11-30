# clean-node

A control Node service used as a false-positive check in the bench.

- `api` (Node / Fastify, :8080): user lookup with a generous Postgres pool, short acquire timeout, and admission control.
- `db` (Postgres 16): seeded with 2,000 user rows.
