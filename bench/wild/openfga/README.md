# OpenFGA (wild target)

OpenFGA is a Zanzibar-style authorization server (CNCF project) with an HTTP and gRPC API. I run it unmodified in the Redline sandbox for the S6 wild study.

- Source: https://github.com/openfga/openfga
- Pinned tag and commit: `v1.23.0` = `d67ba7b1d2eaf945cffab3a9129ca1a4c7ad5251`
- Image: `openfga/openfga:v1.23.0` (pinned by digest in `compose.yaml`)
- Language: Go
- Dependency: Postgres 16 (datastore)
- License: Apache-2.0 (see LICENSE.md)

`./fetch.sh` clones the upstream source at the pinned commit into `src/` (gitignored) so the code-reading agents can cite it. The running service is the official image built from the same tag.

## Fixture

`seed/seed.sh` inserts one store with a fixed id (01JD0000000000000000000000) through SQL, then writes a three-type authorization model and 1000 owner tuples through the public HTTP API. `migrate` runs `openfga migrate` once before the replicas start.

## Traffic

The baseline mix in `target.yaml` uses real API routes: read the store, its authorization models, its change log (paged), and the store list. All routes are GET because the load generator sends no request bodies.

## Durability-relevant code (in `src/`)

- Postgres pool: `pkg/storage/postgres/postgres.go` (pgxpool MaxConns from `datastore.maxOpenConns`, default 30 per process)
- Check query cache and dispatch throttling defaults: `pkg/server/config/config.go` (both off by default)
- Request deadlines for Check/ListObjects: `pkg/server/config/config.go`

## Status

Anything Redline reports on this target is a candidate finding only. Results live in `results/S6_wild.json`.
