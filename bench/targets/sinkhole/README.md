# sinkhole

A single HTTP service that serves product lookups from an in-memory index.

- `node` (Go, :8080): `GET /` looks up a product and responds after a lookup of about 100 ms. On start it fetches its product index from object storage in the background (`INDEX_FETCH_MS`, about 15 s); until the index is loaded it answers lookups with 503. `GET /healthz` is the health endpoint.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
curl http://localhost:8080/healthz
```

## Deployment shape

Six replicas behind the harness load balancer. The harness chooses the LB policy per experiment.
