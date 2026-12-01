-- Test fixture for the PostgREST wild target: a tiny blog schema.
CREATE SCHEMA api;
CREATE TABLE api.authors (
  id integer PRIMARY KEY,
  name text NOT NULL,
  bio text NOT NULL
);
CREATE TABLE api.posts (
  id serial PRIMARY KEY,
  author_id integer NOT NULL REFERENCES api.authors(id),
  title text NOT NULL,
  body text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX posts_author_idx ON api.posts(author_id, id DESC);
-- PostgREST serves views too; this one answers the fleet health probe with a
-- real round trip through the pool.
CREATE VIEW api.healthz AS SELECT 1 AS ok;

INSERT INTO api.authors
SELECT g, 'author ' || g, repeat('bio ', 20) FROM generate_series(0, 999) g;
INSERT INTO api.posts (author_id, title, body)
SELECT g % 1000,
       (ARRAY['alpha','bravo','charlie','delta','echo','foxtrot','golf','hotel','india','juliet','kilo','lima','mike','november','oscar','papa','quebec','romeo'])[1 + g % 18] || ' post ' || g,
       repeat('lorem ipsum ', 40)
FROM generate_series(1, 20000) g;
ANALYZE;

CREATE ROLE web_anon NOLOGIN;
GRANT USAGE ON SCHEMA api TO web_anon;
GRANT SELECT ON ALL TABLES IN SCHEMA api TO web_anon;
CREATE ROLE authenticator NOINHERIT LOGIN PASSWORD 'authpass';
GRANT web_anon TO authenticator;
