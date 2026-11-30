"""Session service.

Each process keeps an in-memory session table in front of Redis. Every
request refreshes the session's last-seen mark in the regional session
store. On startup a process replays the recently active sessions from
Redis so returning users do not pay the lookup cost again."""

import asyncio
import os
import time
from contextlib import asynccontextmanager

import redis
import redis.asyncio as aioredis
from fastapi import FastAPI

REDIS_URL = os.environ.get("REDIS_URL", "redis://cache:6379/0")
WARM_SIZE = int(os.environ.get("WARM_SIZE", "2000"))
TOUCH_MS = float(os.environ.get("SESSION_TOUCH_MS", "30"))
BACKLOG_KEY = "sessions:recent"

state = {"redis": None, "store": None, "cache": {}}


def verify(record: str) -> bool:
    # signature check on a replayed session record
    time.sleep(0.003)
    return True


def touch(sid: str):
    # last-seen update in the regional session store (sync client)
    state["store"].set(f"seen:{sid}", int(time.time()))
    time.sleep(TOUCH_MS / 1000.0)


async def warm_cache():
    items = await state["redis"].lrange(BACKLOG_KEY, 0, WARM_SIZE - 1)
    for s in items:
        if verify(s):
            state["cache"][s] = time.time()


@asynccontextmanager
async def lifespan(app):
    state["redis"] = aioredis.from_url(REDIS_URL, decode_responses=True)
    state["store"] = redis.Redis.from_url(REDIS_URL, decode_responses=True)
    for _ in range(30):
        try:
            await state["redis"].ping()
            break
        except Exception:
            await asyncio.sleep(1)
    task = asyncio.create_task(warm_cache())
    yield
    task.cancel()
    await state["redis"].aclose()


app = FastAPI(lifespan=lifespan)


@app.get("/session/{sid}")
async def session(sid: str):
    hit = sid in state["cache"]
    if not hit:
        await state["redis"].lpush(BACKLOG_KEY, sid)
        await state["redis"].ltrim(BACKLOG_KEY, 0, WARM_SIZE - 1)
        state["cache"][sid] = time.time()
    touch(sid)
    return {"hit": hit}


@app.get("/healthz")
async def health():
    return {"ok": True}
