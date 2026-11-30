// StartPage is the home screen: a single input ("paste a GitHub repo
// or path to compose.yaml"), three example chips sourced from the
// server's /api/examples endpoint (which scans bench/targets so the
// server never hard-codes a target name), and a "watch a recorded
// investigation" fallback.
//
// On submit we POST to /api/investigations which returns the new id,
// then route to /investigation/<id>. The orchestrator is not wired in
// yet; the live view falls back to the demo SSE stream for the created
// id. That matches the existing behaviour so the UI chain always works.

import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';

import {
  createInvestigation,
  getExamples,
  listInvestigations,
} from '../lib/api';
import type { Example, InvestigationSummary } from '../lib/api';
import { formatRelative } from '../lib/format';

export function StartPage() {
  const nav = useNavigate();
  const [link, setLink] = useState('');
  const [profile, setProfile] = useState('fast');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const [examples, setExamples] = useState<Example[]>([]);
  const [examplesLoading, setExamplesLoading] = useState(true);
  const [recent, setRecent] = useState<InvestigationSummary[]>([]);

  useEffect(() => {
    let cancelled = false;
    getExamples()
      .then((es) => {
        if (!cancelled) setExamples(es);
      })
      .catch(() => {
        // Non-fatal; just hide the chips if the server isn't up.
      })
      .finally(() => {
        if (!cancelled) setExamplesLoading(false);
      });
    listInvestigations()
      .then((xs) => {
        if (!cancelled) setRecent(xs);
      })
      .catch(() => {});
    return () => { cancelled = true; };
  }, []);

  // Pick three "featured" examples for the chip row. Prefer ones with a
  // non-empty description so we don't surface placeholder dirs.
  const featured = useMemo(() => {
    const scored = examples.map((e) => ({ ...e, score: e.description ? 1 : 0 }));
    scored.sort((a, b) => b.score - a.score);
    return scored.slice(0, 3);
  }, [examples]);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    const target = link.trim();
    if (!target) return;
    await launch(target);
  }

  async function launch(target: string) {
    setBusy(true);
    setErr(null);
    try {
      const inv = await createInvestigation(target, profile);
      nav(`/investigation/${encodeURIComponent(inv.id)}?target=${encodeURIComponent(target)}`);
    } catch (e) {
      // Even if the POST fails (e.g. the server isn't up) still route
      // to the demo investigation so the user can see the UI.
      setErr((e as Error).message);
      nav(`/investigation/demo?target=${encodeURIComponent(target)}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="narrow start-hero">
      <h1>Find what makes it collapse, then what keeps it there.</h1>
      <p className="sub">
        Paste a GitHub repo, image, or compose file. Redline will build it, drive it, and
        hunt for the conditions that take it down and keep it down.
      </p>
      <form className="start-input" onSubmit={submit}>
        <input
          type="text"
          placeholder="github.com/you/your-service, an image, or path/to/compose.yaml"
          value={link}
          onChange={(e) => setLink(e.target.value)}
          aria-label="paste a link"
          disabled={busy}
        />
        <select
          value={profile}
          onChange={(e) => setProfile(e.target.value)}
          aria-label="profile"
          className="profile-select"
          disabled={busy}
        >
          <option value="fast">fast (10 m)</option>
          <option value="thorough">thorough (30 m)</option>
          <option value="deep">deep (2 h)</option>
        </select>
        <button type="submit" className="primary" disabled={busy || !link.trim()}>
          {busy ? 'starting' : 'start'}
        </button>
      </form>
      {err && (
        <div className="muted" style={{ marginTop: 10, fontSize: 12 }}>
          server not reachable: {err}. Routed to the demo investigation instead.
        </div>
      )}
      <div className="chips" aria-label="example targets">
        {examplesLoading && <span className="chip chip-loading">loading examples</span>}
        {!examplesLoading && featured.length === 0 && (
          <span className="chip chip-empty">no examples found; run from the project root</span>
        )}
        {featured.map((ex) => (
          <button
            key={ex.name}
            type="button"
            className="chip"
            onClick={() => launch(ex.path)}
            disabled={busy}
            title={ex.description}
          >
            {ex.name}
          </button>
        ))}
      </div>
      <div className="watch">
        <button type="button" className="button" onClick={() => nav('/replay/demo')}>
          watch a recorded investigation
        </button>
      </div>
      {examples.length > featured.length && (
        <section className="examples-all" aria-label="all examples">
          <h3>all bench targets</h3>
          <ul>
            {examples.map((ex) => (
              <li key={ex.name}>
                <button type="button" onClick={() => launch(ex.path)} disabled={busy}>
                  <strong>{ex.name}</strong>
                  {ex.description && <span className="desc muted"> &middot; {ex.description}</span>}
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
      {recent.length > 0 && (
        <section className="recent" aria-label="recent investigations">
          <h3>recent investigations</h3>
          <ul>
            {recent.slice(0, 6).map((inv) => (
              <li key={inv.id}>
                <button type="button" onClick={() => nav(`/investigation/${inv.id}`)}>
                  <strong>{inv.target?.ref ?? inv.id}</strong>
                  <span className="dim"> &middot; {inv.state}</span>
                  <span className="dim"> &middot; {formatRelative(inv.created_at)}</span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
