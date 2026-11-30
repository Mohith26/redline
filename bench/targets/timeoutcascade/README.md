# timeoutcascade

A two-service pipeline.

- `edge` (Node / Fastify, :8080): forwards to the backend, returns 504 on upstream timeout.
- `back` (Node / Fastify, :8081): does per-request work whose latency rises mildly with concurrency.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Six edge replicas, one backend. Baseline is uniform `GET /`.
