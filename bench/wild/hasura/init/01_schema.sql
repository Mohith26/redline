-- Test fixture for the Hasura wild target: a tiny blog schema.
CREATE TABLE public.authors (
  id integer PRIMARY KEY,
  name text NOT NULL,
  bio text NOT NULL
);
CREATE TABLE public.posts (
  id serial PRIMARY KEY,
  author_id integer NOT NULL REFERENCES public.authors(id),
  title text NOT NULL,
  body text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX posts_author_idx ON public.posts(author_id, id DESC);
INSERT INTO public.authors
SELECT g, 'author ' || g, repeat('bio ', 20) FROM generate_series(0, 999) g;
INSERT INTO public.posts (author_id, title, body)
SELECT g % 1000,
       (ARRAY['alpha','bravo','charlie','delta','echo','foxtrot','golf','hotel','india','juliet','kilo','lima','mike','november','oscar','papa','quebec','romeo'])[1 + g % 18] || ' post ' || g,
       repeat('lorem ipsum ', 40)
FROM generate_series(1, 20000) g;
ANALYZE;

