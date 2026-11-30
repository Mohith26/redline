# gcspiral

A small report generator.

- `report` (Go, :8080): `GET /` returns a JSON array of 256 rows, each carrying a 4 KiB blob. Rows are freshly built per request.

Container memory limit is 160 MiB and `GOMEMLIMIT` is 128 MiB.

## Build and run

```
docker compose up --build
curl http://localhost:8080/ > /dev/null
```

## Deployment shape

Six replicas behind the harness LB.
