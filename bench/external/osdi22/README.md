# OSDI'22 Metastability examples

Upstream: https://github.com/lexiangh/Metastability

We clone it shallow into `bench/external/osdi22-src/` (gitignored). The adapters in this directory know how to drive each example without modifying the upstream repo, and to produce the metrics the harness expects.

Status (from Phase 0 #6, notes/phase0.md):
- `GC_Metastability`: builds directly via its Dockerfile on Apple Silicon with `--platform linux/amd64`. Adapter in `gc/` wraps `run.sh` and parses `job.csv` / `gc.csv`.
- `Retry_Metastability`: upstream assumes 4 EC2 VMs and SSH. Adapter in `retry/` stands up a Mongo replica set plus a Go client in docker-compose on one host; the trigger is `docker update --cpus` locally.
- `LookasideCache_Metastability`: upstream assumes 4 bare VMs with PHP 7.2. Not practical on Apple Silicon. Mechanism is instead re-implemented in the zoo as `bench/targets/stampede` (labeled as the OSDI'22 lookaside mechanism in BENCH.md).

Clone:

```
git clone --depth 1 https://github.com/lexiangh/Metastability bench/external/osdi22-src
```
