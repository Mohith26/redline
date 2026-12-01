// Landing page. Copy lives in src/content/landing.json (drawn from
// README.md and checked by tools/numcheck); the three demo cards draw
// their sparkline, method, and trial count from the recorded demo packs
// in public/bundles, so every number on the page is a measured value.

import { useEffect, useState } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { api, loadPack, type Example, type Investigation } from '../lib/api';
import type { ReplayBundle, ReplayEvent } from '../types/replay';
import { fmtDate, fmtLoad, fmtPct, shortRun } from '../lib/format';
import { readBundleFromURL } from '../lib/gzip';
import { REPO_URL, STATIC, asset } from '../lib/env';
import { StaticNote } from '../components/Note';
import copy from '../content/landing.json';

// DemoSample mirrors internal/api DemoSample (web/public/bundles/index.json).
export interface DemoSample {
  pack: string;
  file: string;
  run: string;
  target: string;
  status: string;
  title: string;
  detail: string;
  full_chain: boolean;
  fix?: 'accepted' | 'rejected' | 'none';
  values?: Record<string, number>;
}

// Cards appear in this order when present.
const ORDER = ['timeoutcascade', 'mailgate', 'sinkhole'];

export function fixLabel(d: { fix?: string }): string {
  if (d.fix === 'accepted') return 'fix accepted';
  if (d.fix === 'rejected') return 'fix rejected';
  return 'detect only';
}

export function methodLabel(m?: string): string {
  if (m === 'team') return 'Agent team';
  if (m === 'sweep') return 'Sweep search';
  if (m === 'single_agent') return 'Single agent';
  if (m === 'random') return 'Random search';
  return m ? m.replace(/_/g, ' ') : 'Method not recorded';
}

const ARR = (
  <svg className="arr" viewBox="0 0 10 10" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden>
    <path d="M2 8 8 2M3.5 2H8v4.5" />
  </svg>
);

export function StartPage() {
  const loc = useLocation();
  const [demos, setDemos] = useState<DemoSample[]>([]);

  useEffect(() => {
    fetch(asset('/bundles/index.json'))
      .then((r) => (r.ok ? r.json() : { samples: [] }))
      .then((j: { samples?: DemoSample[] }) => {
        const s = (j.samples ?? []).filter((x) => x.pack);
        s.sort((a, b) => rank(a.target) - rank(b.target));
        setDemos(s);
      })
      .catch(() => setDemos([]));
  }, []);

  useEffect(() => {
    if (!loc.hash) return;
    const el = document.getElementById(loc.hash.slice(1));
    if (el) el.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }, [loc.hash, demos.length]);

  const first = demos[0];
  return (
    <div className="wrap">
      <header className="hero">
        <div>
          <h1 className="h-display">Redline</h1>
          <p className="intro">{emphasize(copy.intro, 'every number here was measured, not projected')}</p>
          <div className="links">
            {first && <Link to={`/demo/${first.pack}`}>Watch a recorded investigation</Link>}
            <Link to={{ hash: '#how' }}>How it works</Link>
            <a href={REPO_URL}>{STATIC ? 'Source on GitHub (private for now)' : 'GitHub'}</a>
          </div>
        </div>
        {demos.length > 0 && (
          <div className="count">
            <b>{demos.length}</b>recorded investigations
          </div>
        )}
      </header>

      <section className="pick" id="demos">
        <h2 className="h-section">Where do you want to start?</h2>
        <p className="sub">Each one is a real run on a laptop fleet, replayed in your browser from its recorded artifacts.</p>
        <div className="cards">
          {demos.map((d) => (
            <DemoCard key={d.pack} d={d} />
          ))}
        </div>
      </section>

      <section className="sec" id="how">
        <h2 className="h-section">How it works</h2>
        <p className="sub">One investigation, start to finish. A model can suggest a suspect; only the judge can confirm one.</p>
        <ol className="steps">
          {copy.how.map((s, i) => (
            <li key={s.t}>
              <span className="n">{String(i + 1).padStart(2, '0')}</span>
              <b>{s.t}</b>
              <span className="d">{s.d}</span>
            </li>
          ))}
        </ol>
      </section>

      <section className="sec" id="not-yet">
        <h2 className="h-section">What v0.1.0 does not do yet</h2>
        <p className="sub">The goal is a tool that finds the conditions that take a service down, with a verified fix. This release is not there yet.</p>
        <ul className="notyet">
          {copy.notyet.map((t) => (
            <li key={t}>{t}</li>
          ))}
        </ul>
      </section>

      <section className="sec" id="run">
        <h2 className="h-section">Run it on a service</h2>
        {STATIC ? (
          <div style={{ marginTop: 14 }}>
            <StaticNote />
            <p className="sub">A real investigation needs Docker and takes about 15 to 30 minutes on a laptop.</p>
          </div>
        ) : (
          <LocalRuns />
        )}
      </section>
    </div>
  );
}

// emphasize sets one phrase of the intro in ink, as the personal site does.
function emphasize(text: string, phrase: string) {
  const i = text.indexOf(phrase);
  if (i < 0) return text;
  return (
    <>
      {text.slice(0, i)}
      <em>{phrase}</em>
      {text.slice(i + phrase.length)}
    </>
  );
}

function rank(t: string): number {
  const i = ORDER.indexOf(t);
  return i < 0 ? ORDER.length : i;
}

interface CardData {
  method?: string;
  bundle?: ReplayBundle;
}

function DemoCard({ d }: { d: DemoSample }) {
  const [data, setData] = useState<CardData>({});
  useEffect(() => {
    let live = true;
    Promise.all([loadPack(d.pack).catch(() => null), readBundleFromURL<ReplayBundle>(asset(`/bundles/${d.file}`)).catch(() => null)]).then(([p, b]) => {
      if (live) setData({ method: p?.investigation.ledger?.method, bundle: b ?? undefined });
    });
    return () => {
      live = false;
    };
  }, [d.pack, d.file]);
  const sentence = (copy.cards as Record<string, string>)[d.pack] ?? d.title;
  const trials = d.values?.trials;
  return (
    <Link className="pcard" to={`/demo/${d.pack}/finding`} data-testid="demo-card">
      <div className="vis">{data.bundle ? <Sparkline b={data.bundle} run={d.run} /> : null}</div>
      <div className="body">
        <h3>{d.target}</h3>
        <p>{sentence}</p>
        <div className="meta">
          <span>
            {methodLabel(data.method)}
            {trials != null ? ` · ${trials} trials` : ''}
          </span>
          <span className="go">Open{ARR}</span>
        </div>
      </div>
    </Link>
  );
}

// Sparkline: the key run's measured goodput (ink), its trigger band
// (accent) and recovery window (quiet), from the recorded replay bundle.
function Sparkline({ b, run }: { b: ReplayBundle; run: string }) {
  const W = 360;
  const H = 170;
  const padX = 18;
  const top = 34;
  const bot = 26;
  const g = b.goodput as [number, number][];
  const tMax = Math.max(1, g.length ? g[g.length - 1][0] : 1);
  const x = (t: number) => padX + (t / tMax) * (W - 2 * padX);
  const y = (v: number) => top + (1 - Math.max(0, Math.min(1, v))) * (H - top - bot);
  const d = g.map(([t, v], i) => `${i ? 'L' : 'M'}${x(t).toFixed(1)},${y(v).toFixed(1)}`).join('');
  const bands = (b.events as ReplayEvent[]).filter((e) => e.band_end_t != null && e.band_end_t > e.t);
  const trig = bands.find((e) => e.kind === 'trigger_on');
  const rec = bands.find((e) => e.kind === 'trigger_off');
  const pct = (px: number) => `${(px / W) * 100}%`;
  return (
    <>
      <svg viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" role="img" aria-label="goodput of the key run, with its trigger band">
        {rec && <rect x={x(rec.t)} y={top - 8} width={x(rec.band_end_t!) - x(rec.t)} height={H - top - bot + 8} fill="var(--band-rec)" />}
        {trig && (
          <>
            <rect x={x(trig.t)} y={top - 8} width={x(trig.band_end_t!) - x(trig.t)} height={H - top - bot + 8} fill="var(--accent-soft)" />
            <line x1={x(trig.t)} x2={x(trig.t)} y1={top - 8} y2={H - bot} stroke="var(--accent)" strokeWidth={1} vectorEffect="non-scaling-stroke" />
          </>
        )}
        <line x1={padX} x2={W - padX} y1={y(0)} y2={y(0)} stroke="var(--line)" vectorEffect="non-scaling-stroke" />
        <line x1={padX} x2={W - padX} y1={y(1)} y2={y(1)} stroke="var(--line)" strokeDasharray="2 4" vectorEffect="non-scaling-stroke" />
        <path d={d} fill="none" stroke="var(--ink)" strokeWidth={1.5} strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
      </svg>
      {trig && <span className="vtag" style={{ left: pct(x(trig.t) + 6), color: 'var(--accent-ink)' }}>trigger</span>}
      {rec && x(rec.band_end_t!) - x(rec.t) > 70 && <span className="vtag" style={{ left: pct(x(rec.t) + 6) }}>recovery</span>}
      <span className="vtag bottom" style={{ left: pct(padX) }}>goodput, {shortRun(run)}</span>
    </>
  );
}

// LocalRuns is the server build's start form and the runs on disk.
function LocalRuns() {
  const nav = useNavigate();
  const [target, setTarget] = useState('');
  const [profile, setProfile] = useState<'fast' | 'standard'>('fast');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [examples, setExamples] = useState<Example[]>([]);
  const [invs, setInvs] = useState<Investigation[] | null>(null);

  useEffect(() => {
    api.examples().then((r) => setExamples(r.examples)).catch(() => setExamples([]));
    api.investigations().then((r) => setInvs(r.investigations)).catch(() => setInvs(null));
  }, []);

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
  const chips = examples
    .filter((e) => !e.name.startsWith('clean'))
    .sort((a, b) => rank(a.name) - rank(b.name))
    .slice(0, 5);

  return (
    <>
      <p className="sub">Paste a GitHub repo, an image, or a compose file. This needs Docker on this machine.</p>
      <form
        className="start-input"
        onSubmit={(e) => {
          e.preventDefault();
          void start();
        }}
      >
        <input aria-label="target" placeholder="github.com/you/service, or bench/targets/sinkhole" value={target} onChange={(e) => setTarget(e.target.value)} />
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
      {chips.length > 0 && (
        <div className="start-row">
          <span className="faint small">Try</span>
          {chips.map((c) => (
            <button key={c.name} type="button" className={`ex-chip ${target === c.path ? 'on' : ''}`} onClick={() => setTarget(c.path)} title={c.description}>
              {c.name}
            </button>
          ))}
        </div>
      )}
      {invs && (
        <div className="inv-list">
          <div className="stage-caption">
            <h3 className="h-sub">Investigations on disk</h3>
            <span className="faint small">{invs.length} found</span>
          </div>
          {invs.length === 0 && <div className="empty">No investigations in the runs directory yet.</div>}
          {invs.map((inv) => {
            const k = inv.runs.find((r) => r.id === inv.key_run);
            return (
              <Link key={inv.id} to={inv.finding_id ? `/finding/${inv.id}` : `/investigation/${inv.id}`} className="inv-row">
                <span className="tgt">{inv.target}</span>
                <span className="muted small hide-n" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  {inv.headline ?? inv.target_ref}
                </span>
                <span className="faint small hide-n num">{k ? `${shortRun(k.id, k.started_at).replace(/ at .*/, '')}: ${fmtPct(k.stats.goodput_tail)} at ${fmtLoad(k.load_x)}` : ''}</span>
                <span className="faint small num" style={{ textAlign: 'right' }}>{fmtDate(inv.created_at)}</span>
              </Link>
            );
          })}
        </div>
      )}
    </>
  );
}
