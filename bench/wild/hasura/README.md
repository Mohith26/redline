# Hasura GraphQL Engine (community edition) (wild target)

Hasura GraphQL Engine (community edition) is a GraphQL and REST engine over Postgres. I run it unmodified in the Redline sandbox for the S6 wild study.

- Source: https://github.com/hasura/graphql-engine
- Pinned tag and commit: `v2.51.9` = `ff4c853daf2a5b01bc59d8b6e8e2ac3885dcf722`
- Image: `hasura/graphql-engine:v2.51.9-ce` (pinned by digest in `compose.yaml`)
- Language: Haskell
- Dependency: Postgres 16 (data source and metadata catalog)
- License: Apache-2.0 (the `server/` engine; the community-edition image is used, not the EE binary) (see LICENSE.md)

`./fetch.sh` clones the upstream source at the pinned commit into `src/` (gitignored) so the code-reading agents can cite it. The running service is the official image built from the same tag.

## Fixture

`init/01_schema.sql` creates 1000 authors and 20000 posts. `seed/seed.sh` runs inside `hasura-init`: one engine alone tracks both tables and publishes three RESTified GET endpoints (`/api/rest/authors/:id`, `/api/rest/authors/:id/posts`, `/api/rest/search?q=`) in the metadata catalog, then stops. The replicas start only after it exits and load that metadata.

## Traffic

The baseline mix in `target.yaml` uses real API routes: author by id, the author's 20 latest posts, and a title prefix search, all through RESTified GraphQL queries. All routes are GET because the load generator sends no request bodies.

## Durability-relevant code (in `src/`)

- Postgres pool settings (`HASURA_GRAPHQL_PG_CONNECTIONS` default 50, stripes, idle timeout): `server/src-lib/Hasura/Server/Init/Arg/Command/Serve.hs`, `server/src-lib/Hasura/Backends/Postgres/Connection/`
- Metadata sync between replicas through the catalog: `server/src-lib/Hasura/Server/`

## Status

Anything Redline reports on this target is a candidate finding only. Results live in `results/S6_wild.json`.
