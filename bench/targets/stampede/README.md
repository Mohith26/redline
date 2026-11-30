# stampede

A read-heavy product catalog.

- `catalog` (Python / FastAPI, :8080): serves `GET /product/{id}`.
- `db` (Postgres 16): product rows.
- `cache` (Redis 7): read-through cache in front of Postgres, 5 minute TTL.

On a miss, the service loads the row from Postgres and writes it into Redis. On startup the catalog seeds 5,000 product rows.

## Build and run

```
docker compose up --build
curl http://localhost:8080/product/42
```

## Deployment shape

Six catalog replicas, one Postgres, one Redis. Baseline traffic is a uniform random `GET /product/{id}` mix.
