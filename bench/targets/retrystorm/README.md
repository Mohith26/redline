# retrystorm

A three-tier HTTP pipeline.

- `edge` (Go, :8080): public ingress, forwards to the API.
- `api` (Go, :8081): business logic, calls the storage service.
- `store` (Go, :8082): simulated datastore with concurrency-sensitive latency.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Default fleet is six edge replicas (0.5 CPU each), one api, one store. Baseline load is applied to the edge.
