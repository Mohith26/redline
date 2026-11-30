// Backend service. Does per-request work with concurrency-sensitive latency.
import Fastify from "fastify";

const app = Fastify({ logger: false });

let inFlight = 0;

app.get("/", async (req, reply) => {
  inFlight += 1;
  try {
    // median ~40 ms, p99 climbs past 300 ms as concurrency grows
    const base = 30 + Math.random() * 20;
    const extra = inFlight * 3;
    const lat = Math.min(base + extra, 2000);
    await new Promise((r) => setTimeout(r, lat));
    return { ok: true };
  } finally {
    inFlight -= 1;
  }
});

app.get("/healthz", async () => ({ ok: true }));

const port = parseInt(process.env.PORT || "8081", 10);
app.listen({ host: "0.0.0.0", port }).then(() => {
  console.log("back on", port);
});
