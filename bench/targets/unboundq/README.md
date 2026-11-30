# unboundq

A single-service work queue.

- `queue` (Go, :8080): accepts work on `POST /`, hands it to a pool of worker goroutines (`WORKERS`, default 16), and answers when the job is done. Each job takes about 50 ms. `GET /depth` reports the number of waiting jobs. `GET /healthz` is a liveness probe.

## Build and run

```
docker compose up --build
curl -X POST http://localhost:8080/
curl http://localhost:8080/depth
```

## Deployment shape

Six replicas behind the harness load balancer, each with 0.5 CPU and `WORKERS=2`.
