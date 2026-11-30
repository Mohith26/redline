"""Auth-wrapped proxy.

The service makes outbound calls to an "identity provider" (idp) that
issues short-lived access tokens. When the token is close to expiry,
the service refreshes it. Refresh is serialized across the process so
we do not burn quota."""

import asyncio
import os
import time
from contextlib import asynccontextmanager

import httpx
from fastapi import FastAPI

IDP_URL = os.environ.get("IDP_URL", "http://idp:8081")

state = {"token": "", "exp": 0.0, "lock": asyncio.Lock(), "http": None}


async def refresh_token():
    """Fetch a new access token. Caller holds state["lock"]."""
    r = await state["http"].post(IDP_URL + "/token")
    j = r.json()
    state["token"] = j["access_token"]
    state["exp"] = time.time() + j["expires_in"]


async def get_token():
    # Fast path: token still fresh. This check is unsynchronized so it
    # does not add overhead to healthy traffic.
    if state["token"] and state["exp"] - time.time() > 2:
        return state["token"]
    # Slow path: serialize and refresh.
    async with state["lock"]:
        if not state["token"] or state["exp"] - time.time() < 2:
            await refresh_token()
    return state["token"]


@asynccontextmanager
async def lifespan(app):
    state["http"] = httpx.AsyncClient(timeout=1.0)
    yield
    await state["http"].aclose()


app = FastAPI(lifespan=lifespan)


@app.get("/")
async def root():
    tok = await get_token()
    # Use the token for a downstream call.
    r = await state["http"].get(IDP_URL + "/api", headers={"Authorization": tok})
    return {"status": r.status_code}


@app.get("/healthz")
async def health():
    return {"ok": True}
