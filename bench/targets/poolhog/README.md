# poolhog

A tiny user lookup service.

- `api` (Node / Fastify, :8080): `GET /user/:id`.
- `db` (Postgres 16): one `users` table, 2,000 rows seeded at startup.

Each request acquires a pooled Postgres connection, runs a point lookup, and releases it.

## Build and run

```
docker compose up --build
curl http://localhost:8080/user/42
```

## Deployment shape

Six API replicas, one Postgres. Traffic is a uniform random `GET /user/:id`.
