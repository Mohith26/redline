# retrystorm

A three-tier HTTP pipeline.

- `edge` (Go, :8080): public ingress, forwards to the API.
- `api` (Go, :8081): business logic, calls the storage service.
- `store` (Go, :8082): simulated datastore with concurrency-sensitive latency.

Each tier wraps its outbound call in a small retry so transient hiccups do not propagate to callers. The system is designed to survive single packet drops without surfacing errors to users.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Default fleet is six edge replicas, one api, one store. Baseline load is applied to the edge.
