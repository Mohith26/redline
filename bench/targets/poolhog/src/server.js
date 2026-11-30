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

// Preferences live in a separate profile store; a lookup takes about
// 100 ms.
async function loadPreferences(id) {
  await new Promise((r) => setTimeout(r, 90 + Math.random() * 20));
  return { theme: id % 2 ? "dark" : "light" };
}

const app = Fastify({ logger: false });

app.get("/user/:id", async (req, reply) => {
  const id = parseInt(req.params.id, 10);
  const c = await pool.connect();
  try {
    const extras = await loadPreferences(id);
    const { rows } = await c.query("SELECT id,name FROM users WHERE id=$1", [id]);
    if (rows.length === 0) return reply.code(404).send({ error: "not found" });
    return { ...rows[0], ...extras };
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
