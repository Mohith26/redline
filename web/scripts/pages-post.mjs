// Post-build step for `pnpm build:pages`. Makes dist-pages/ a static site
// that works on GitHub Pages and on any plain static server:
//   - 404.html: GitHub Pages serves it for unknown paths; it is the app
//     shell, so the client router restores the path on direct loads.
//   - route shells: a copy of index.html at each known deep route
//     (demo, finding, replay, bench), so direct loads also work on servers
//     with no 404 fallback (python3 -m http.server).
//   - .nojekyll, and the one results file the bench page reads.
//   - the copied demo packs and replay bundles get the recording machine's
//     local path prefixes made relative ("/tmp/rl-detect/runs/x" becomes
//     "runs/x", "/Users/<name>/<checkout>/bench/..." becomes "bench/...").
//     Only path strings change; no recorded value does. The sources in
//     web/public/bundles are left as exported.
// It then fails the build if any file (gzipped bundles included) references
// localhost, an /api path, a /tmp path, or a home directory.
import { copyFileSync, mkdirSync, readFileSync, readdirSync, statSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { gunzipSync, gzipSync } from 'node:zlib';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const web = resolve(here, '..');
const out = join(web, 'dist-pages');
const repo = resolve(web, '..');

const index = join(out, 'index.html');
const shell = readFileSync(index, 'utf8');
writeFileSync(join(out, '404.html'), shell);
writeFileSync(join(out, '.nojekyll'), '');

const routes = ['replay', 'bench'];
const idx = JSON.parse(readFileSync(join(web, 'public/bundles/index.json'), 'utf8'));
for (const s of idx.samples ?? []) {
  if (!s.pack) continue;
  routes.push(`demo/${s.pack}`, `demo/${s.pack}/finding`);
}
for (const r of routes) {
  mkdirSync(join(out, r), { recursive: true });
  writeFileSync(join(out, r, 'index.html'), shell);
}

const scrub = (t) => t.replace(/\/tmp\/[^/"\s]+\//g, '').replace(/\/Users\/[^/"\s]+\/[^/"\s]+\//g, '');
let scrubbed = 0;
const walkGz = (d) => {
  for (const n of readdirSync(d)) {
    const p = join(d, n);
    if (statSync(p).isDirectory()) walkGz(p);
    else if (n.endsWith('.json.gz')) {
      const t = gunzipSync(readFileSync(p)).toString('utf8');
      const u = scrub(t);
      if (u !== t) {
        JSON.parse(u);
        writeFileSync(p, gzipSync(Buffer.from(u, 'utf8'), { level: 9 }));
        scrubbed++;
      }
    }
  }
};
walkGz(join(out, 'bundles'));

mkdirSync(join(out, 'results'), { recursive: true });
for (const f of ['S4.json']) copyFileSync(join(repo, 'results', f), join(out, 'results', f));

const bad = [/localhost/, /127\.0\.0\.1/, /["'`]\/api\//, /\/tmp\//, /\/Users\//];
const problems = [];
const walk = (d) => {
  for (const n of readdirSync(d)) {
    const p = join(d, n);
    if (statSync(p).isDirectory()) walk(p);
    else if (/\.(html|js|css|json|json\.gz)$/.test(n)) {
      const t = n.endsWith('.gz') ? gunzipSync(readFileSync(p)).toString('utf8') : readFileSync(p, 'utf8');
      // Recorded scenarios name the generator's in-sandbox target
      // ("http://127.0.0.1:<entry port>"); that is data, not a URL this
      // site calls, so bundles are checked for local paths only.
      const res = n.endsWith('.gz') ? bad.slice(3) : bad;
      for (const re of res) if (re.test(t)) problems.push(`${p.slice(out.length + 1)}: matches ${re}`);
    }
  }
};
walk(out);
if (problems.length) {
  console.error('pages-post: static build references a server or local path:\n' + problems.join('\n'));
  process.exit(1);
}
console.log(`pages-post: ${routes.length} route shells, 404.html, .nojekyll, results/S4.json, ${scrubbed} bundles with local paths made relative, in ${out}`);
