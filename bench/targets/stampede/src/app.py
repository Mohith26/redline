"""Catalog service. Reads product rows from Postgres with a Redis cache
in front, keyed by product id."""

import asyncio
import os
import random
from contextlib import asynccontextmanager

import asyncpg
import redis.asyncio as aioredis
from fastapi import FastAPI, HTTPException

PG_DSN = os.environ.get("PG_DSN", "postgres://app:app@db:5432/app")
REDIS_URL = os.environ.get("REDIS_URL", "redis://cache:6379/0")
CACHE_TTL = int(os.environ.get("CACHE_TTL", "600"))
N_PRODUCTS = int(os.environ.get("N_PRODUCTS", "20000"))
PG_POOL = int(os.environ.get("PG_POOL", "2"))

state = {"pg": None, "redis": None}


async def seed_db(c):
    await c.execute(
        "CREATE TABLE IF NOT EXISTS products ("
        "id int primary key, name text, price int)"
    )
    count = await c.fetchval("SELECT count(*) FROM products")
    if count == 0:
        rows = [(i, f"item-{i}", 100 + i % 900) for i in range(1, N_PRODUCTS + 1)]
        await c.executemany("INSERT INTO products VALUES ($1,$2,$3) ON CONFLICT DO NOTHING", rows)


async def warm_cache(c):
    """Fill the cache from the catalog once per deploy so the first
    requests after a rollout are served from Redis."""
    r = state["redis"]
    if not await r.set("catalog:warm-lock", "1", nx=True, ex=120):
        for _ in range(120):
            if await r.exists("catalog:warm"):
                return
            await asyncio.sleep(0.5)
        return
    rows = await c.fetch("SELECT id,name,price FROM products")
    pipe = r.pipeline(transaction=False)
    for row in rows:
        pipe.set(f"product:{row['id']}", str(dict(row)), ex=CACHE_TTL)
    await pipe.execute()
    await r.set("catalog:warm", "1", ex=CACHE_TTL)


@asynccontextmanager
async def lifespan(app):
    for _ in range(60):
        try:
            state["pg"] = await asyncpg.create_pool(PG_DSN, min_size=1, max_size=PG_POOL)
            break
        except Exception:
            await asyncio.sleep(1)
    state["redis"] = aioredis.from_url(REDIS_URL, decode_responses=True)
    async with state["pg"].acquire() as c:
        try:
            await seed_db(c)
        except asyncpg.exceptions.UniqueViolationError:
            pass
        await warm_cache(c)
    yield
    await state["pg"].close()
    await state["redis"].aclose()


app = FastAPI(lifespan=lifespan)


async def load_from_db(pid: int):
    async with state["pg"].acquire() as c:
        # catalog query: product row plus pricing rules (about 100 ms)
        row = await c.fetchrow(
            "SELECT id,name,price, pg_sleep(0.1) FROM products WHERE id=$1", pid
        )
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
    return await product(random.randint(1, N_PRODUCTS))
