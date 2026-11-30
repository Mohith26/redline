// User lookup service. Fastify in front, Postgres in back.
import Fastify from "fastify";
import pg from "pg";

const { Pool } = pg;

const pool = new Pool({
  connectionString: process.env.PG_URL || "postgres://app:app@db:5432/app",
  max: 4,
  connectionTimeoutMillis: 30000,
  idleTimeoutMillis: 30000,
});

async function ensureSchema() {
  const c = await pool.connect();
  try {
    await c.query(
      "CREATE TABLE IF NOT EXISTS users (id int primary key, name text)"
    );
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
  const id = parseInt(req.params.id, 10);
  const c = await pool.connect();
  try {
    // Simulated per-request datastore work. At pool=4 and ~100 ms per
    // request the service's throughput ceiling is ~40 req/s. Baseline
    // (30 rps) sits comfortably, but the 1.8x trigger (54 rps) exhausts
    // the pool; callers queue for up to the 30 s acquire timeout before
    // their 2 s client timeout fires, then the client retries, and the
    // pool is permanently saturated until load drops.
    await new Promise((r) => setTimeout(r, 100));
    const { rows } = await c.query("SELECT id,name FROM users WHERE id=$1", [id]);
    if (rows.length === 0) return reply.code(404).send({ error: "not found" });
    return rows[0];
  } finally {
    c.release();
  }
});

app.get("/healthz", async () => ({ ok: true }));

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
  console.log("poolhog listening on", port);
};
start();
