# coldstart

A session lookup service.

- `sess` (Python / FastAPI, :8080): keeps an in-memory session table per replica and refreshes each session's last-seen mark in the session store on every request (about 30 ms). On startup it replays up to 2,000 recently active session ids from a shared Redis list into its table.
- `cache` (Redis 7): shared recent-session list and last-seen marks.

`GET /session/{sid}` is served from the in-process table when present, otherwise it records the id in the shared list and in the local table. `GET /healthz` is the health endpoint.

## Build and run

```
docker compose up --build
curl http://localhost:8080/session/s1
```

## Deployment shape

Six session replicas (1 CPU each), one Redis. The harness drives `GET /session/s{id}` with a uniform random id.
