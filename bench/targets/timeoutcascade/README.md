# timeoutcascade

A two-service pipeline.

- `edge` (Node / Fastify, :8080): forwards each request to the backend and returns 504 if the backend does not answer within `UPSTREAM_TIMEOUT_MS`.
- `back` (Node / Fastify, :8081): runs a report query on one of `QUERY_SLOTS` query slots (about 20 ms per query); requests wait for a free slot.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Six edge replicas (0.5 CPU each), one backend with 4 query slots. Baseline is uniform `GET /`.
