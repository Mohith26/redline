# mailgate

A toy two-tier mail service.

- `gateway` (Go, port 8080): fronts user traffic, authenticates sessions, forwards to mailbox.
- `mailbox` (Go, port 8081): stores and searches messages.

Routes on gateway:
- `GET  /inbox?user=<id>` list a user's inbox
- `POST /send?user=<id>` send a message (JSON body)
- `GET  /search?user=<id>&q=<term>` search by term
- `GET  /healthz` liveness

The gateway keeps a per-user session with a rotating nonce. The mailbox verifies the nonce on every call. Baseline is driven by `/inbox` at a few hundred RPS per replica.

## Build and run

```
docker compose up --build
curl 'http://localhost:8080/inbox?user=u1'
```

## Deployment shape

Default fleet is six gateway replicas behind the harness load balancer. The mailbox runs as a single process. No persistent store is used; messages are hardcoded.

## Related

This target has the same failure shape described in Microsoft's public report of the Nov 12, 2026 M365 outage. It is a toy and not a reproduction of their systems.
