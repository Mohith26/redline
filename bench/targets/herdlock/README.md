# herdlock

An auth-wrapped proxy.

- `proxy` (Python / FastAPI, :8080): forwards every request to the idp's `/api` after attaching an access token. The token is cached in-process and refreshed from the idp when it is close to expiry. Each request gets a 2 s budget (`REQUEST_BUDGET_S`) and answers 504 when it runs out.
- `idp` (Python / FastAPI, :8081): issues tokens (15 s TTL, about 200 ms to issue) and serves `/api` (about 40 ms). It processes requests on 8 request slots.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Six proxy replicas (1 CPU each), one idp.
