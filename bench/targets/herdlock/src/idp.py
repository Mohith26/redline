"""Toy identity provider.

Issues short-lived access tokens and serves the protected /api resource.
Requests are processed by a fixed number of request slots."""

import asyncio
import os
import secrets

from fastapi import FastAPI

SLOTS = int(os.environ.get("IDP_SLOTS", "8"))
EXPIRES = int(os.environ.get("TOKEN_TTL", "15"))
TOKEN_MS = float(os.environ.get("TOKEN_MS", "200"))
API_MS = float(os.environ.get("API_MS", "40"))

app = FastAPI()
slots = asyncio.Semaphore(SLOTS)


@app.post("/token")
async def token():
    async with slots:
        # key lookup + signing
        await asyncio.sleep(TOKEN_MS / 1000.0)
        return {"access_token": secrets.token_hex(8), "expires_in": EXPIRES}


@app.get("/api")
async def api():
    async with slots:
        await asyncio.sleep(API_MS / 1000.0)
        return {"ok": True}


@app.get("/healthz")
async def health():
    return {"ok": True}
