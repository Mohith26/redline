# Dex (wild target)

Dex is an OpenID Connect identity provider (CNCF project). I run it unmodified in the Redline sandbox for the S6 wild study.

- Source: https://github.com/dexidp/dex
- Pinned tag and commit: `v2.46.1` = `75eb19238e10fc4750e7efb05a4031b254b04029`
- Image: `ghcr.io/dexidp/dex:v2.46.1` (pinned by digest in `compose.yaml`)
- Language: Go
- Dependency: Postgres 16 (storage)
- License: Apache-2.0 (see LICENSE.md)

`./fetch.sh` clones the upstream source at the pinned commit into `src/` (gitignored) so the code-reading agents can cite it. The running service is the official image built from the same tag.

## Fixture

`config/config.yaml`: Postgres storage with default pool settings, the built-in password DB, one mock connector, one static client, and `alwaysShowLoginScreen: true` so `/auth` renders the connector page (200) instead of redirecting to the issuer host, which the load generator on the host cannot resolve.

## Traffic

The baseline mix in `target.yaml` uses real API routes: start an authorization request (`/auth`, lists connectors and looks up the client in storage), fetch the JWKS (`/keys`), and read discovery. All routes are GET because the load generator sends no request bodies.

## Durability-relevant code (in `src/`)

- SQL pool: `storage/sql/config.go` (SetMaxOpenConns defaults to 5 per process)
- Garbage collection of expired auth requests every 5 min: `server/server.go`
- Signing-key cache in front of storage: `server/server.go` (keyCacher)

## Status

Anything Redline reports on this target is a candidate finding only. Results live in `results/S6_wild.json`.
