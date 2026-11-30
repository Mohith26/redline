// Backend service. Does per-request work with concurrency-sensitive latency.
import Fastify from "fastify";

const app = Fastify({ logger: false });

let inFlight = 0;

app.get("/", async (req, reply) => {
  inFlight += 1;
  try {
    // Baseline latency is comfortably under the edge's 150 ms timeout,
    // but per-request cost grows superlinearly with concurrency so a
    // modest load spike pushes the backend's p99 past 300 ms. The edge
    // times out, the edge retries (max=2), concurrency rises further,
    // and the cascade is set in.
    const base = 15 + Math.random() * 10;
    const extra = inFlight * inFlight * 0.5;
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
