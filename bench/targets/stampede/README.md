# stampede

A read-heavy product catalog.

- `catalog` (Python / FastAPI, :8080): serves `GET /product/{id}`; `GET /` returns a random product.
- `db` (Postgres 16): product rows.
- `cache` (Redis 7): read-through cache in front of Postgres, 10 minute TTL.

On a miss, the service loads the product (row plus pricing rules, about 100 ms) from Postgres and writes it into Redis. On startup the catalog seeds 20,000 products and one replica fills the cache from the catalog.

## Build and run

```
docker compose up --build
curl http://localhost:8080/product/42
```

## Deployment shape

Six catalog replicas (1 CPU, Postgres pool of 2 each), one Postgres, one Redis. Baseline traffic is `GET /` (uniform random product).
