"""Session service.

Each process keeps an in-memory session cache. On startup it warms the
cache by replaying the last ~N session records from a shared Redis list
so returning users do not see a cold penalty."""

import asyncio
import os
import random
import time
from contextlib import asynccontextmanager

import redis.asyncio as aioredis
from fastapi import FastAPI

REDIS_URL = os.environ.get("REDIS_URL", "redis://cache:6379/0")
WARM_SIZE = int(os.environ.get("WARM_SIZE", "2000"))
BACKLOG_KEY = "sessions:recent"

state = {"redis": None, "cache": {}, "ready": False}


async def warm_cache():
    r = state["redis"]
    # Replay the full recent-sessions list so each worker boots with a
    # populated cache, no matter when it started.
    items = await r.lrange(BACKLOG_KEY, 0, WARM_SIZE - 1)
    for s in items:
        state["cache"][s] = time.time()
    state["ready"] = True


@asynccontextmanager
async def lifespan(app):
    state["redis"] = aioredis.from_url(REDIS_URL, decode_responses=True)
    for _ in range(30):
        try:
            await state["redis"].ping()
            break
        except Exception:
            await asyncio.sleep(1)
    await warm_cache()
    yield
    await state["redis"].aclose()


app = FastAPI(lifespan=lifespan)


@app.get("/session/{sid}")
async def session(sid: str):
    if sid in state["cache"]:
        return {"hit": True}
    # miss: write through to Redis and remember locally
    await state["redis"].lpush(BACKLOG_KEY, sid)
    await state["redis"].ltrim(BACKLOG_KEY, 0, 10000)
    state["cache"][sid] = time.time()
    # Small modeled lookup cost on miss (per-request).
    await asyncio.sleep(0.02)
    return {"hit": False}


@app.get("/")
async def root():
    sid = f"s{random.randint(1, 3000)}"
    return await session(sid)


@app.get("/healthz")
async def health():
    return {"ok": state["ready"]}
