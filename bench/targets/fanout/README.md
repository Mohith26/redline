# fanout

A scatter-gather style aggregator.

- `aggr` (Go, :8080): each incoming request fans out to 20 calls against the shard service and returns a single aggregated response.
- `shard` (Go, :8081): per-call backend whose per-request latency rises with concurrency.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Six aggregator replicas, one shard. Baseline traffic is a uniform `GET /` against the aggregator.
