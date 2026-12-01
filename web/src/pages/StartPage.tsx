import { useEffect, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, type Example, type Investigation } from '../lib/api';
import type { ReplayBundle } from '../types/replay';
import { ReplayPlayer } from '../components/ReplayPlayer';
import { fmtDate, fmtLoad, fmtPct, goodputColor, shortRun } from '../lib/format';
import { readBundleFromURL } from '../lib/gzip';

// Example chips: the MVP demo targets; any that are not on disk are
// replaced by other discovered targets.
const PREFERRED = ['mailgate', 'sinkhole', 'timeoutcascade', 'retrystorm'];

// DemoSample mirrors internal/api DemoSample (web/public/bundles/index.json).
interface DemoSample {
  pack: string;
  file: string;
  run: string;
  target: string;
  status: string;
  title: string;
  detail: string;
  full_chain: boolean;
}

export function StartPage() {
  const nav = useNavigate();
  const [target, setTarget] = useState('');
  const [profile, setProfile] = useState<'fast' | 'standard'>('fast');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [examples, setExamples] = useState<Example[]>([]);
  const [invs, setInvs] = useState<Investigation[] | null>(null);
  const [featured, setFeatured] = useState<{ id: string; reason: string } | null>(null);
  const [featuredInv, setFeaturedInv] = useState<Investigation | null>(null);
  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [demos, setDemos] = useState<DemoSample[]>([]);
  const [demoBundle, setDemoBundle] = useState<ReplayBundle | null>(null);

  useEffect(() => {
    fetch('/bundles/index.json')
      .then((r) => (r.ok ? r.json() : { samples: [] }))
      .then(async (j: { samples?: DemoSample[] }) => {
        const ss = (j.samples ?? []).filter((x) => x.pack);
        setDemos(ss);
        if (ss[0]?.file) setDemoBundle(await readBundleFromURL<ReplayBundle>(`/bundles/${ss[0].file}`));
      })
      .catch(() => setDemos([]));
  }, []);

  useEffect(() => {
    api.examples().then((r) => setExamples(r.examples)).catch(() => setExamples([]));
    api.investigations().then((r) => setInvs(r.investigations)).catch(() => setInvs(null));
    api
      .featured()
      .then(async (f) => {
        setFeatured(f);
        const [inv, b] = await Promise.all([api.investigation(f.id), api.replay(f.id)]);
        setFeaturedInv(inv.investigation);
        setBundle(b);
      })
      .catch(() => setFeatured(null));
  }, []);

  const fromApi = [
    ...PREFERRED.map((n) => examples.find((e) => e.name === n)).filter(Boolean),
    ...examples.filter((e) => !PREFERRED.includes(e.name) && !e.name.startsWith('clean')),
  ].slice(0, 4) as Example[];
  // With no backend (static hosting) the chips still name the demo targets.
  const chips: Example[] = fromApi.length
    ? fromApi
    : PREFERRED.filter((n) => n !== 'retrystorm' || demos.some((d) => d.target === n)).map((n) => ({ name: n, path: `bench/targets/${n}`, description: '' }));
  const demo = demos[0];

  const start = async () => {
    setErr(null);
    setBusy(true);
    try {
      const r = await api.start(target, profile);
      nav(`/investigation/${r.id}`);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const kr = featuredInv?.runs.find((r) => r.id === featuredInv.key_run);

  return (
    <div className="page">
      <section className="start-hero">
        <h1 className="h-display">Find the load that breaks your service, and the reason it stays broken.</h1>
        <p className="lede" style={{ marginTop: 18 }}>
          Redline builds the service in a local sandbox, drives open-loop traffic at a small fleet, and tests each suspected mechanism against the
          running system. Only the deterministic judge can confirm a collapse.
        </p>
        <form
          className="start-input"
          onSubmit={(e) => {
            e.preventDefault();
            void start();
          }}
        >
          <svg width="18" height="18" viewBox="0 0 18 18" fill="none" stroke="var(--text-3)" strokeWidth="1.6" strokeLinecap="round" aria-hidden>
            <path d="M7.5 10.5l3-3M6 8.5L4.6 9.9a2.5 2.5 0 003.5 3.5L9.5 12M12 9.5l1.4-1.4a2.5 2.5 0 00-3.5-3.5L8.5 6" />
          </svg>
          <input
            aria-label="target"
            placeholder="Paste a GitHub repo, image, or compose file"
            value={target}
            onChange={(e) => setTarget(e.target.value)}
          />
          <div className="seg" role="group" aria-label="profile">
            {(['fast', 'standard'] as const).map((p) => (
              <button type="button" key={p} className={profile === p ? 'on' : ''} onClick={() => setProfile(p)}>
                {p === 'fast' ? 'Fast' : 'Standard'}
              </button>
            ))}
          </div>
          <button className="btn primary" type="submit" disabled={busy || !target.trim()}>
            {busy ? 'Starting' : 'Start'}
          </button>
        </form>
        {err && (
          <div className="error-box" role="alert" style={{ marginTop: 14 }}>
            Could not start: {err}
          </div>
        )}
        <div className="start-row">
          {chips.map((c) => (
            <button key={c.name} type="button" className="ex-chip" onClick={() => setTarget(c.path)} title={c.description}>
              {c.name}
            </button>
          ))}
          <span style={{ flex: 1 }} />
          {demo ? (
            <Link className="btn ghost" to={`/demo/${demo.pack}`} title={demo.title}>
              Watch a recorded investigation
              <svg width="14" height="14" viewBox="0 0 14 14" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round"><path d="M5 3l4 4-4 4" /></svg>
            </Link>
          ) : featured && (
            <Link className="btn ghost" to={`/investigation/${featured.id}`}>
              Watch a recorded investigation
              <svg width="14" height="14" viewBox="0 0 14 14" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round"><path d="M5 3l4 4-4 4" /></svg>
            </Link>
          )}
        </div>
      </section>

      {demo && demoBundle ? (
        <section className="start-stage">
          <div className="stage-caption">
            <div>
              <span style={{ fontWeight: 600 }}>{demo.target}</span>
              <span className="muted"> {demo.title.replace(new RegExp(`^${demo.target},\\s*`), '')}</span>
            </div>
            <Link to={`/demo/${demo.pack}/finding`} className="small muted">Open finding</Link>
          </div>
          <ReplayPlayer bundle={demoBundle} topoHeight={300} speeds={[1, 4]} compact />
          {demos.length > 1 && (
            <div className="start-row" style={{ marginTop: 12 }}>
              <span className="faint small">More recorded investigations:</span>
              {demos.slice(1).map((d) => (
                <Link key={d.pack} className="ex-chip" to={`/demo/${d.pack}/finding`} title={d.title}>{d.target}</Link>
              ))}
            </div>
          )}
        </section>
      ) : bundle && featuredInv && kr && (
        <section className="start-stage">
          <div className="stage-caption">
            <div>
              <span style={{ fontWeight: 600 }}>{featuredInv.target}</span>
              <span className="muted"> at {fmtLoad(kr.load_x)} of its baseline, recorded {fmtDate(featuredInv.created_at)}</span>
            </div>
            <Link to={`/finding/${featuredInv.id}`} className="small muted">Open finding</Link>
          </div>
          <ReplayPlayer bundle={bundle} topoHeight={300} speeds={[1, 4]} compact />
        </section>
      )}

      {invs && <section className="inv-list">
        <div className="stage-caption">
          <h2 className="h-section">Investigations on disk</h2>
          <span className="faint small">{invs ? `${invs.length} found` : ''}</span>
        </div>
        {invs && invs.length === 0 && <div className="empty">No investigations in the runs directory yet. Start one above.</div>}
        {invs?.map((inv) => {
          const k = inv.runs.find((r) => r.id === inv.key_run);
          return (
            <Link key={inv.id} to={inv.finding_id ? `/finding/${inv.id}` : `/investigation/${inv.id}`} className="inv-row">
              <span className="tgt">{inv.target}</span>
              <span className="muted small hide-n" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                {inv.headline ?? inv.target_ref}
              </span>
              <span className="small hide-n num" style={{ color: k ? goodputColor(k.stats.goodput_tail) : undefined }}>
                {k ? `${shortRun(k.id, k.started_at).replace(/ at .*/, '')}: ${fmtPct(k.stats.goodput_tail)} at ${fmtLoad(k.load_x)}` : ''}
              </span>
              <span className="faint small num" style={{ textAlign: 'right' }}>{fmtDate(inv.created_at)}</span>
            </Link>
          );
        })}
      </section>}
    </div>
  );
}
