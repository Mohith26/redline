# clean-py

A small product catalog.

- `catalog` (Python / FastAPI, :8080): `GET /product/{id}` serves products from a Redis cache in front of a simulated backend.
- `cache` (Redis 7): product cache.
