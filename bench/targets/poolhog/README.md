# poolhog

A tiny user lookup service.

- `api` (Node / Fastify, :8080): `GET /user/:id`.
- `db` (Postgres 16): one `users` table, 2,000 rows seeded at startup.

Each request takes a pooled Postgres connection, loads the user's preferences from the profile store, runs a point lookup, and releases the connection.

## Build and run

```
docker compose up --build
curl http://localhost:8080/user/42
```

## Deployment shape

Six API replicas (1 CPU each), one Postgres. Traffic is a uniform random `GET /user/:id`.
