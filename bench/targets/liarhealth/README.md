# liarhealth

A tiny report runner.

- `runner` (Python / FastAPI, :8080): `GET /run/{id}` schedules work on a 4-thread pool and awaits the result. `GET /healthz` answers immediately without touching the pool.

## Build and run

```
docker compose up --build
curl http://localhost:8080/run/1
curl http://localhost:8080/healthz
```

## Deployment shape

Six replicas behind the harness LB. Traffic is a `GET /run/{int}`.
