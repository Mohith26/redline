# coldstart

A session lookup service.

- `sess` (Python / FastAPI, :8080): in-memory session cache per replica. On startup it warms itself by replaying the last 2,000 session ids from a shared Redis list.
- `cache` (Redis 7): shared recent-session list.

`GET /session/{sid}` is served from the in-process cache when present, otherwise it writes through to Redis and records the id locally. `GET /healthz` returns `ok:true` only after warmup finishes.

## Build and run

```
docker compose up --build
curl http://localhost:8080/session/s1
```

## Deployment shape

Six session replicas, one Redis. The harness drives `GET /session/{sid}` with a zipf-ish random id.
