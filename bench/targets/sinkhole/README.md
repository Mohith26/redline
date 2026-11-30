# sinkhole

A single HTTP service.

- `node` (Go, :8080): responds to any path with a small payload after a short delay. `GET /healthz` is a liveness probe. When `MAINTENANCE=1` is set, the service switches to a fast 503 response so it can be drained.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
curl http://localhost:8080/healthz
```

## Deployment shape

Six replicas behind the harness load balancer. The harness chooses the LB policy per experiment.
