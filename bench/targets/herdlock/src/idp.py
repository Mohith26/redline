"""Toy identity provider.

Issues short-lived tokens and rate limits concurrent /token calls."""

import asyncio
import os
import secrets

from fastapi import FastAPI, Response

app = FastAPI()

LIMIT = int(os.environ.get("IDP_CONCURRENCY", "2"))
EXPIRES = int(os.environ.get("TOKEN_TTL", "15"))

sem = asyncio.Semaphore(LIMIT)


@app.post("/token")
async def token():
    async with sem:
        # modeled issuance cost
        await asyncio.sleep(0.2)
        return {"access_token": secrets.token_hex(8), "expires_in": EXPIRES}


@app.get("/api")
async def api():
    await asyncio.sleep(0.01)
    return {"ok": True}


@app.get("/healthz")
async def health():
    return {"ok": True}
