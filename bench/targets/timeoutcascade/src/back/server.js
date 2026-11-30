// Backend service. Runs report queries on a small pool of query slots.
import Fastify from "fastify";

const app = Fastify({ logger: false });

const SLOTS = parseInt(process.env.QUERY_SLOTS || "4", 10);
let busy = 0;
const waiting = [];

function acquire() {
  if (busy < SLOTS) {
    busy += 1;
    return Promise.resolve();
  }
  return new Promise((resolve) => waiting.push(resolve));
}

function release() {
  const next = waiting.shift();
  if (next) {
    next();
  } else {
    busy -= 1;
  }
}

app.get("/", async (req, reply) => {
  await acquire();
  try {
    // Skip work for callers that already hung up while queued.
    if (req.raw.socket && req.raw.socket.destroyed) {
      return reply.code(499).send();
    }
    await new Promise((r) => setTimeout(r, 15 + Math.random() * 10));
    return { ok: true };
  } finally {
    release();
  }
});

app.get("/healthz", async () => ({ ok: true }));

const port = parseInt(process.env.PORT || "8081", 10);
app.listen({ host: "0.0.0.0", port }).then(() => {
  console.log("back on", port);
});
