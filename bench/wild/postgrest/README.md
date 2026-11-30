# PostgREST (wild target)

PostgREST is a standalone web server that turns a Postgres schema into a REST API. I run it unmodified in the Redline sandbox for the S6 wild study.

- Source: https://github.com/PostgREST/postgrest
- Pinned tag and commit: `v13.0.8` = `f9e1af2fa55dbc9f505e11814aaf90ddf7ec3659`
- Image: `postgrest/postgrest:v13.0.8` (pinned by digest in `compose.yaml`)
- Language: Haskell
- Dependency: Postgres 16
- License: MIT (see LICENSE.md)

`./fetch.sh` clones the upstream source at the pinned commit into `src/` (gitignored) so the code-reading agents can cite it. The running service is the official image built from the same tag.

## Fixture

`init/01_schema.sql` creates schema `api` with 1000 authors and 20000 posts, the anonymous role, and a view `api.healthz` so the fleet health probe (`GET /healthz`) is a real round trip through PostgREST's pool. That view is the only addition for Redline; PostgREST itself runs with default settings.

## Traffic

The baseline mix in `target.yaml` uses real API routes: filter posts by author (indexed), fetch an author by id, prefix search on titles, and a keyset page of recent posts. All routes are GET because the load generator sends no request bodies.

## Durability-relevant code (in `src/`)

- Connection pool size and acquisition timeout: `src/PostgREST/Config.hs` (`db-pool` default 10, `db-pool-acquisition-timeout` default 10 s)
- Schema cache reload and pool lifetime: `src/PostgREST/Config.hs`, `src/PostgREST/AppState.hs`

## Status

Anything Redline reports on this target is a candidate finding only. Results live in `results/S6_wild.json`.
