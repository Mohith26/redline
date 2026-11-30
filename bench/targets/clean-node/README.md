# clean-node

A small user lookup service.

- `api` (Node / Fastify, :8080): `GET /user/:id` looks up a user in Postgres.
- `db` (Postgres 16): seeded with 2,000 user rows.
