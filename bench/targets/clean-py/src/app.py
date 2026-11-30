"""Control Python service.

A product lookup with request coalescing in front of a backend cache,
a bounded in-flight counter, and admission control."""

import asyncio
import os
import random
import time
from contextlib import asynccontextmanager

import redis.asyncio as aioredis
from fastapi import FastAPI, HTTPException

REDIS_URL = os.environ.get("REDIS_URL", "redis://cache:6379/0")
CACHE_TTL = int(os.environ.get("CACHE_TTL", "60"))
MAX_INFLIGHT = int(os.environ.get("MAX_INFLIGHT", "128"))

state = {
    "redis": None,
    "pending": {},     # coalesces concurrent misses per key
    "inflight": 0,
}


@asynccontextmanager
async def lifespan(app):
    state["redis"] = aioredis.from_url(REDIS_URL, decode_responses=True)
    for _ in range(30):
        try:
            await state["redis"].ping()
            break
        except Exception:
            await asyncio.sleep(1)
    yield
    await state["redis"].aclose()


app = FastAPI(lifespan=lifespan)


async def load(pid: int):
    # modeled DB cost on miss, with jitter so TTL expiries do not align
    await asyncio.sleep(0.03 + random.random() * 0.01)
    return {"id": pid, "name": f"item-{pid}", "price": 100 + pid}


async def get_or_load(pid: int):
    r = state["redis"]
    key = f"product:{pid}"
    v = await r.get(key)
    if v is not None:
        return {"cached": True}
    if key in state["pending"]:
        return await state["pending"][key]
    fut = asyncio.ensure_future(_load_and_store(key, pid))
    state["pending"][key] = fut
    try:
        return await fut
    finally:
        state["pending"].pop(key, None)


async def _load_and_store(key, pid):
    row = await load(pid)
    # TTL jitter avoids synchronized expiries across replicas
    ttl = CACHE_TTL + random.randint(0, CACHE_TTL // 4)
    await state["redis"].set(key, str(row), ex=ttl)
    return {"cached": False, **row}


@app.get("/product/{pid}")
async def product(pid: int):
    if state["inflight"] >= MAX_INFLIGHT:
        raise HTTPException(503, "busy")
    state["inflight"] += 1
    try:
        return await get_or_load(pid)
    finally:
        state["inflight"] -= 1


@app.get("/")
async def root():
    return await product(random.randint(1, 5000))


@app.get("/healthz")
async def health():
    if state["inflight"] >= MAX_INFLIGHT:
        raise HTTPException(503, "busy")
    return {"ok": True}
