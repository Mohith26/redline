# clean-py

A control Python service used as a false-positive check in the bench.

- `catalog` (Python / FastAPI, :8080): coalesced lookaside cache in front of a simulated backend, bounded in-flight, admission control.
- `cache` (Redis 7): product cache with jittered TTL.
