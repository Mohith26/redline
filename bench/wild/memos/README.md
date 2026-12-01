# Memos (wild target)

Memos is a self-hosted note-taking service with a gRPC-gateway HTTP API. I run it unmodified in the Redline sandbox for the S6 wild study.

- Source: https://github.com/usememos/memos
- Pinned tag and commit: `v0.31.0` = `2b2192d4e153bd04f1d325b60fd880cf00d68b01`
- Image: `neosmemo/memos:0.31.0` (pinned by digest in `compose.yaml`)
- Language: Go
- Dependency: Postgres 16
- License: MIT (see LICENSE.md)

`./fetch.sh` clones the upstream source at the pinned commit into `src/` (gitignored) so the code-reading agents can cite it. The running service is the official image built from the same tag.

## Fixture

`seed/seed.sh` runs inside `memos-init`: it starts one Memos process alone (so the schema migration runs once), creates the first admin user and 1000 public memos with ids m0..m999 through the public API, then stops. The replicas start only after it exits.

## Traffic

The baseline mix in `target.yaml` uses real API routes: get a memo by id, list public memos, get a user, and read the instance profile (all anonymous public endpoints). All routes are GET because the load generator sends no request bodies.

## Durability-relevant code (in `src/`)

- Postgres driver: `store/db/postgres/postgres.go:27` opens `database/sql` without SetMaxOpenConns, so each process has no connection cap
- In-process caches for users, settings and memos: `store/cache/cache.go`, `store/cache.go`
- Startup migration: `store/migrator.go`

## Status

Anything Redline reports on this target is a candidate finding only. Results live in `results/S6_wild.json`.
