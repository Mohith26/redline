# gcspiral

A small report generator.

- `report` (Go, :8080): `GET /` builds a report of 8,192 rows (each row carries tags and its 2 KiB raw record) and returns a checksum summary as JSON. Rows are freshly built per request. `GET /healthz` is a liveness probe.

Each replica runs with 0.5 CPU, a 384 MiB container memory limit, and `GOMEMLIMIT=64MiB`.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Six replicas behind the harness LB.
