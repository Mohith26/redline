# clean-go

A control: a well-built Go service used as a false-positive check in the bench.

- `api` (Go, :8080): simple request handler with sharded per-user state, bounded queue, admission control, and a readiness-aware health check.

## Build and run

```
docker compose up --build
curl 'http://localhost:8080/?user=u1'
```
