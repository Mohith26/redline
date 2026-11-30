# clean-go

A small Go session-counter service.

- `api` (Go, :8080): request handler that counts requests per user; `GET /healthz` is the health endpoint.

## Build and run

```
docker compose up --build
curl 'http://localhost:8080/?user=u1'
```
