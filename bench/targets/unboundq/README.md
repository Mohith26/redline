# unboundq

A single-service work queue.

- `queue` (Go, :8080): accepts work on `POST /`, enqueues it, and 16 worker goroutines drain it. Each job takes about 10 ms to process. `GET /depth` reports current queue length.

The queue is in process memory. A sustained arrival rate under the drain rate shrinks the queue; above it the queue grows.

## Build and run

```
docker compose up --build
curl -X POST http://localhost:8080/
curl http://localhost:8080/depth
```

## Deployment shape

Six replicas behind the harness load balancer.
