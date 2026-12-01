// Bench: results/S1.json as a dot plot (targets by methods), plus the S4
// cores study. Each S1 dot opens the investigation it came from when one
// can be identified.

import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api, type BenchCell, type BenchResults } from '../lib/api';
import { fmtDate, fmtDuration, fmtPct } from '../lib/format';

const METHODS = ['random', 'sweep', 'single_agent', 'team'];
const METHOD_LABEL: Record<string, string> = { random: 'Random', sweep: 'Sweep', single_agent: 'Single agent', team: 'Agent team' };

interface S4 {
  title: string;
  target: string;
  run_at: string;
  redline_commit: string;
  rows: Record<string, number>[];
}

export function BenchPage() {
  const nav = useNavigate();
  const [b, setB] = useState<BenchResults | null>(null);
  const [s4, setS4] = useState<S4 | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [hover, setHover] = useState<{ c: BenchCell; x: number; y: number; link?: string } | null>(null);

  useEffect(() => {
    api.bench().then(setB).catch((e) => setErr((e as Error).message));
    api.result<S4>('S4').then(setS4).catch(() => setS4(null));
  }, []);

  const targets = useMemo(() => {
    if (!b) return [] as string[];
    const seen: string[] = [];
    b.cells.forEach((c) => !seen.includes(c.target) && seen.push(c.target));
    return seen.sort((a, z) => Number(a.startsWith('clean')) - Number(z.startsWith('clean')) || a.localeCompare(z));
  }, [b]);

  if (err) return <div className="page"><div className="error-box">{err}</div></div>;
  if (!b) return <div className="page"><div className="empty">Loading bench</div></div>;

  // A real investigation takes minutes; a cell that ended in under 5 s did
  // not run one (the harness recorded an immediate failure).
  const ran = (c: BenchCell) => (c.wall_s ?? 0) >= 5;
  const nNotRun = b.cells.filter((c) => !ran(c)).length;
  const W = 1160;
  const rowH = 30;
  const L = 150;
  const T = 64;
  const colW = (W - L - 20) / METHODS.length;
  const H = T + targets.length * rowH + 10;

  return (
    <div className="page">
      <h1 className="h-display">Bench</h1>
      {b.missing ? (
        <p className="lede" style={{ marginTop: 18 }}>
          Does each search method find the planted bug, and what does it cost? That is the S1 matrix, and there is no results/S1.json yet: it has not run, so no detection rate is claimed.
        </p>
      ) : (
        <p className="lede" style={{ marginTop: 18 }}>
          Does each search method find the planted bug, and what does it cost? One dot per recorded cell of {b.study}
          {b.ts ? `, written ${fmtDate(b.ts)}` : ''}.
          {nNotRun > 0 && ` ${nNotRun} of ${b.cells.length} cells ended in under 5 s, so no investigation ran for them; they are drawn dashed and are not counted.`}
        </p>
      )}

      {b.cells.length > 0 && (
      <div className="card plot" style={{ padding: '18px 18px 8px', marginTop: 22, position: 'relative' }}>
        <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label="bench dot plot">
          {METHODS.map((m, j) => {
            const cs = b.cells.filter((c) => c.method === m);
            const r = cs.filter(ran);
            return (
              <g key={m}>
                <text className="axis-title" x={L + j * colW + colW / 2} y={20} textAnchor="middle" style={{ fontWeight: 500, fill: 'var(--ink)' }}>{METHOD_LABEL[m]}</text>
                <text className="tick" x={L + j * colW + colW / 2} y={40} textAnchor="middle">
                  found {r.filter((c) => c.found).length} of {r.length} that ran{cs.length !== r.length ? `, ${cs.length - r.length} did not run` : ''}
                </text>
              </g>
            );
          })}
          {targets.map((t, i) => {
            const y = T + i * rowH + rowH / 2;
            return (
              <g key={t}>
                {i > 0 && t.startsWith('clean') && !targets[i - 1].startsWith('clean') && (
                  <line x1={0} x2={W} y1={y - rowH / 2} y2={y - rowH / 2} stroke="var(--line-strong)" />
                )}
                <text className="tick" x={L - 16} y={y + 4} textAnchor="end" style={{ fill: 'var(--text-2)', fontSize: 13 }}>{t}</text>
                <line x1={L} x2={W - 20} y1={y} y2={y} stroke="var(--line)" />
                {METHODS.map((m, j) => {
                  const cs = b.cells.map((c, idx) => ({ c, idx })).filter(({ c }) => c.target === t && c.method === m);
                  return cs.map(({ c, idx }, k) => {
                    const cx = L + j * colW + colW / 2 + (k - (cs.length - 1) / 2) * 16;
                    const link = b.links?.[String(idx)];
                    const r = ran(c) ? 3.5 + Math.min(4, Math.sqrt(c.wall_s ?? 0) / 5) : 4;
                    return (
                      <circle
                        key={idx}
                        className="dot"
                        cx={cx}
                        cy={y}
                        r={r}
                        fill={c.found ? 'var(--red)' : 'var(--surface)'}
                        stroke={c.found ? 'var(--red)' : ran(c) ? 'var(--text-2)' : 'var(--text-3)'}
                        strokeWidth={1.5}
                        strokeDasharray={ran(c) ? undefined : '2 2'}
                        style={{ cursor: link ? 'pointer' : 'default' }}
                        onMouseEnter={() => setHover({ c, x: cx, y, link: link?.id })}
                        onMouseLeave={() => setHover(null)}
                        onClick={() => link && nav(`/finding/${link.id}`)}
                      />
                    );
                  });
                })}
              </g>
            );
          })}
        </svg>
        {hover && (
          <div className="tip" style={{ left: `${(hover.x / W) * 100}%`, top: `${(hover.y / H) * 100}%`, transform: 'translate(14px, -50%)' }}>
            <div className="pt">{hover.c.target}, {METHOD_LABEL[hover.c.method] ?? hover.c.method}, seed {hover.c.seed}</div>
            <div className="faint">
              {hover.c.found ? 'found' : 'not found'} · wall {fmtDuration(hover.c.wall_s ?? 0)} · tokens {hover.c.tokens ?? 0} · ${hover.c.usd ?? 0}
            </div>
            <div className="faint">{hover.link ? 'click to open the investigation (matched by target, hypothesis, wall time)' : 'no investigation on disk matches this cell'}</div>
          </div>
        )}
        <div className="legend" style={{ padding: '0 4px 8px' }}>
          <span><i style={{ background: 'var(--red)', borderRadius: '50%' }} />found the planted bug</span>
          <span><i style={{ border: '1.5px solid var(--text-2)', borderRadius: '50%' }} />ran, not found (size grows with wall time)</span>
          <span><i style={{ border: '1.5px dashed var(--text-3)', borderRadius: '50%' }} />ended in under 5 s, no investigation ran</span>
          <span className="faint">Controls (clean-*) have no planted bug; an orange dot there is a false positive.</span>
        </div>
      </div>
      )}

      {s4 && (
        <section className="f-section">
          <div className="sec-head">
            <div>
              <h2 className="h-section">{s4.title}</h2>
              <div className="muted small" style={{ marginTop: 4 }}>results/S4.json, {s4.target}, run {fmtDate(s4.run_at)}, commit {s4.redline_commit.slice(0, 7)}. Mean goodput over a 30 s run at each load.</div>
            </div>
          </div>
          <S4Grid s4={s4} />
        </section>
      )}
    </div>
  );
}

function S4Grid({ s4 }: { s4: S4 }) {
  const keys = Object.keys(s4.rows[0] ?? {}).filter((k) => k.startsWith('goodput_'));
  const loads = keys.map((k) => k.replace('goodput_', '').replace('_', '.').replace('x', ''));
  const W = 640;
  const L = 90;
  const T = 30;
  const cw = (W - L - 10) / keys.length;
  const rh = 46;
  const H = T + s4.rows.length * rh + 30;
  return (
    <div className="plot" style={{ maxWidth: 820 }}>
      <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label="goodput by cores and load">
        {loads.map((l, j) => (
          <text key={l} className="tick" x={L + j * cw + cw / 2} y={18} textAnchor="middle">{l}x</text>
        ))}
        {s4.rows.map((r, i) => (
          <g key={i}>
            <text className="tick" x={L - 14} y={T + i * rh + rh / 2 + 4} textAnchor="end" style={{ fill: 'var(--text-2)', fontSize: 13 }}>{r.cores} {r.cores === 1 ? 'core' : 'cores'}</text>
            {keys.map((k, j) => {
              const g = r[k];
              const col = g >= 0.9 ? 'var(--green)' : g >= 0.5 ? 'var(--amber)' : 'var(--red)';
              return (
                <g key={k}>
                  <rect x={L + j * cw + 4} y={T + i * rh + 4} width={cw - 8} height={rh - 8} rx={6} fill={g >= 0.9 ? 'var(--green-soft)' : g >= 0.5 ? 'var(--amber-soft)' : 'var(--red-soft)'} />
                  <text x={L + j * cw + cw / 2} y={T + i * rh + rh / 2 + 5} textAnchor="middle" className="num" style={{ fill: col, fontSize: 13.5, fontWeight: 500 }}>{fmtPct(g)}</text>
                </g>
              );
            })}
          </g>
        ))}
        <text className="axis-title" x={L + (W - L) / 2} y={H - 6} textAnchor="middle">offered load, multiple of {s4.rows[0]?.baseline_rps} rps</text>
      </svg>
    </div>
  );
}
