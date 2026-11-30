"""Report runner.

Incoming jobs are handed to a small worker pool. The event loop stays
free to answer health checks and metrics while workers chew through
their queue."""

import asyncio
import os
import random
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import asynccontextmanager

from fastapi import FastAPI

POOL_SIZE = int(os.environ.get("POOL_SIZE", "4"))


state = {"pool": None}


@asynccontextmanager
async def lifespan(app):
    state["pool"] = ThreadPoolExecutor(max_workers=POOL_SIZE)
    yield
    state["pool"].shutdown(wait=False, cancel_futures=True)


app = FastAPI(lifespan=lifespan)


def heavy(seed: int) -> int:
    # Render the report: a blocking call into the reporting library.
    rnd = random.Random(seed)
    time.sleep(0.08 + rnd.random() * 0.04)
    return seed


@app.get("/run/{sid}")
async def run(sid: int):
    loop = asyncio.get_running_loop()
    v = await loop.run_in_executor(state["pool"], heavy, sid)
    return {"v": v}


@app.get("/")
async def root():
    return await run(random.randint(1, 1_000_000))


@app.get("/healthz")
async def health():
    return {"ok": True}
