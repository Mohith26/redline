"""Auth-wrapped proxy.

The service makes outbound calls to an "identity provider" (idp) that
issues short-lived access tokens. When the token is close to expiry,
the service refreshes it."""

import asyncio
import os
import time
from contextlib import asynccontextmanager

import httpx
from fastapi import FastAPI
from fastapi.responses import JSONResponse

IDP_URL = os.environ.get("IDP_URL", "http://idp:8081")
REQUEST_BUDGET_S = float(os.environ.get("REQUEST_BUDGET_S", "2.0"))

state = {"token": "", "exp": 0.0, "lock": asyncio.Lock(), "http": None}


async def refresh_token():
    """Fetch a new access token. Caller holds state["lock"]."""
    r = await state["http"].post(IDP_URL + "/token")
    j = r.json()
    state["token"] = j["access_token"]
    state["exp"] = time.time() + j["expires_in"]


async def get_token():
    if state["token"] and state["exp"] - time.time() > 2:
        return state["token"]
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
    try:
        async with asyncio.timeout(REQUEST_BUDGET_S):
            tok = await get_token()
            r = await state["http"].get(IDP_URL + "/api", headers={"Authorization": tok})
    except TimeoutError:
        return JSONResponse({"error": "request budget exceeded"}, status_code=504)
    return {"status": r.status_code}


@app.get("/healthz")
async def health():
    return {"ok": True}
