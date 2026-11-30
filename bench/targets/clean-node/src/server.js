// Clean-node control: Fastify + Postgres with generous pool, short
// acquire timeout, and admission control.
import Fastify from "fastify";
import pg from "pg";

const { Pool } = pg;

const pool = new Pool({
  connectionString: process.env.PG_URL || "postgres://app:app@db:5432/app",
  max: 20,
  connectionTimeoutMillis: 1000,
  idleTimeoutMillis: 30000,
});

const MAX_INFLIGHT = parseInt(process.env.MAX_INFLIGHT || "200", 10);
let inFlight = 0;

async function ensureSchema() {
  const c = await pool.connect();
  try {
    await c.query("CREATE TABLE IF NOT EXISTS users (id int primary key, name text)");
    const { rows } = await c.query("SELECT count(*) FROM users");
    if (parseInt(rows[0].count, 10) === 0) {
      const values = [];
      const args = [];
      for (let i = 1; i <= 2000; i++) {
        values.push(`($${args.length + 1},$${args.length + 2})`);
        args.push(i, `user-${i}`);
      }
      await c.query(`INSERT INTO users VALUES ${values.join(",")}`, args);
    }
  } finally {
    c.release();
  }
}

const app = Fastify({ logger: false });

app.get("/user/:id", async (req, reply) => {
  if (inFlight >= MAX_INFLIGHT) {
    return reply.code(503).send({ error: "busy" });
  }
  inFlight += 1;
  try {
    const id = parseInt(req.params.id, 10);
    const c = await pool.connect();
    try {
      const { rows } = await c.query("SELECT id,name FROM users WHERE id=$1", [id]);
      if (rows.length === 0) return reply.code(404).send({ error: "not found" });
      return rows[0];
    } finally {
      c.release();
    }
  } finally {
    inFlight -= 1;
  }
});

app.get("/healthz", async (req, reply) => {
  if (inFlight >= MAX_INFLIGHT) {
    return reply.code(503).send({ ok: false });
  }
  return { ok: true };
});

const port = parseInt(process.env.PORT || "8080", 10);
const start = async () => {
  for (let i = 0; i < 30; i++) {
    try {
      await ensureSchema();
      break;
    } catch (e) {
      await new Promise((r) => setTimeout(r, 1000));
    }
  }
  await app.listen({ host: "0.0.0.0", port });
  console.log("clean-node on", port);
};
start();
