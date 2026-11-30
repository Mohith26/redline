# liarhealth

A tiny report runner.

- `runner` (Python / FastAPI, :8080): `GET /run/{id}` renders a report on a thread pool (`POOL_SIZE` threads) and returns the result. `GET /` runs a random report. `GET /healthz` is the health endpoint the load balancer polls.

## Build and run

```
docker compose up --build
curl http://localhost:8080/run/1
curl http://localhost:8080/healthz
```

## Deployment shape

Six replicas behind the harness LB, each with 1 CPU and `POOL_SIZE=2`. Traffic is `GET /run/{id}`.
