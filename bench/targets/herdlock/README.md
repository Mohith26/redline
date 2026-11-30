# herdlock

An auth-wrapped proxy.

- `proxy` (Python / FastAPI, :8080): forwards every request to the idp after attaching a short-lived access token. Refreshes the token in-process when close to expiry.
- `idp` (Python / FastAPI, :8081): issues tokens (15s TTL by default) and serves a tiny `/api` endpoint.

## Build and run

```
docker compose up --build
curl http://localhost:8080/
```

## Deployment shape

Six proxy replicas, one idp.
