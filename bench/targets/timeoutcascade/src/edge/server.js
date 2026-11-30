// Edge service. Fronts an external HTTP API and forwards to a backend.
import Fastify from "fastify";
import { request } from "undici";

const BACK_URL = process.env.BACK_URL || "http://back:8081";

// Snappy timeout on upstream calls so one slow backend does not bog down
// the edge.
const UPSTREAM_TIMEOUT_MS = parseInt(
  process.env.UPSTREAM_TIMEOUT_MS || "150",
  10
);

const app = Fastify({ logger: false });

app.get("/", async (req, reply) => {
  try {
    const { statusCode, body } = await request(BACK_URL + "/", {
      bodyTimeout: UPSTREAM_TIMEOUT_MS,
      headersTimeout: UPSTREAM_TIMEOUT_MS,
    });
    reply.code(statusCode);
    return await body.text();
  } catch (e) {
    reply.code(504);
    return "upstream_timeout";
  }
});

app.get("/healthz", async () => ({ ok: true }));

const port = parseInt(process.env.PORT || "8080", 10);
app.listen({ host: "0.0.0.0", port }).then(() => {
  console.log("edge on", port);
});
