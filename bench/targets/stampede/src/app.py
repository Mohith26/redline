"""Catalog service. Reads product rows from Postgres with a Redis cache
in front, keyed by product id. TTL is 5 minutes."""

import asyncio
import os
import random
from contextlib import asynccontextmanager

import asyncpg
import redis.asyncio as aioredis
from fastapi import FastAPI, HTTPException

PG_DSN = os.environ.get("PG_DSN", "postgres://app:app@db:5432/app")
REDIS_URL = os.environ.get("REDIS_URL", "redis://cache:6379/0")
CACHE_TTL = int(os.environ.get("CACHE_TTL", "300"))

state = {"pg": None, "redis": None}


@asynccontextmanager
async def lifespan(app):
    for _ in range(30):
        try:
            state["pg"] = await asyncpg.create_pool(PG_DSN, min_size=2, max_size=8)
            break
        except Exception:
            await asyncio.sleep(1)
    state["redis"] = aioredis.from_url(REDIS_URL, decode_responses=True)
    async with state["pg"].acquire() as c:
        await c.execute(
            "CREATE TABLE IF NOT EXISTS products ("
            "id int primary key, name text, price int)"
        )
        count = await c.fetchval("SELECT count(*) FROM products")
        if count == 0:
            rows = [(i, f"item-{i}", 100 + i) for i in range(1, 5001)]
            await c.executemany(
                "INSERT INTO products VALUES ($1,$2,$3)", rows
            )
    yield
    await state["pg"].close()
    await state["redis"].aclose()


app = FastAPI(lifespan=lifespan)


async def load_from_db(pid: int):
    # Modeled DB work. The real cost is small; the planted bug is that
    # concurrent misses do not coalesce, so after FLUSHALL every in-flight
    # request hits the pool at once. The 100 ms per-query cost here makes
    # the pool saturate quickly under the trigger's cache-flush event.
    async with state["pg"].acquire() as c:
        await asyncio.sleep(0.1)
        row = await c.fetchrow("SELECT id,name,price FROM products WHERE id=$1", pid)
    if row is None:
        return None
    return {"id": row["id"], "name": row["name"], "price": row["price"]}


@app.get("/product/{pid}")
async def product(pid: int):
    key = f"product:{pid}"
    r = state["redis"]
    cached = await r.get(key)
    if cached is not None:
        return {"cached": True, "raw": cached}
    row = await load_from_db(pid)
    if row is None:
        raise HTTPException(404)
    await r.set(key, str(row), ex=CACHE_TTL)
    return {"cached": False, **row}


@app.get("/healthz")
async def health():
    return {"ok": True}


@app.get("/")
async def root():
    pid = random.randint(1, 5000)
    return await product(pid)
