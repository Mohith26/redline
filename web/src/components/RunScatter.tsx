// RunScatter: every recorded experiment as a dot at (measured load, tail
// goodput). Pre-fix runs are solid, verify runs (fix applied) are rings.

import { useState } from 'react';
import type { RunInfo } from '../lib/api';
import { fmtLoad, fmtPct, humanClass, shortRun, verdictColor } from '../lib/format';

export function RunScatter({ runs, selected, onSelect, frontier, wide }: { runs: RunInfo[]; selected?: string; onSelect?: (id: string) => void; frontier?: number; wide?: boolean }) {
  const [hover, setHover] = useState<RunInfo | null>(null);
  const W = wide ? 1160 : 640;
  const H = 300;
  const L = 52;
  const R = 16;
  const T = 16;
  const B = 44;
  const pts = runs.filter((r) => r.stats.rows > 0 && r.load_x != null);
  // Trial engines recover between trials, so the tail is flat; the lowest
  // goodput in the trial and the judge's verdict say more.
  const trialMode = pts.some((r) => r.trial?.verdict);
  const gv = (r: RunInfo) => (trialMode ? r.stats.goodput_min : r.stats.goodput_tail);
  const maxX = Math.max(2, ...pts.map((r) => r.load_x!)) * 1.08;
  const minX = Math.min(1, ...pts.map((r) => r.load_x!)) * 0.92;
  const x = (v: number) => L + ((v - minX) / (maxX - minX)) * (W - L - R);
  const y = (g: number) => T + (1 - g) * (H - T - B);
  const ticks: number[] = [];
  for (let v = Math.ceil(minX * 2) / 2; v <= maxX; v += 0.5) ticks.push(v);
  // Jitter identical points horizontally so overlapping runs stay visible.
  const seen = new Map<string, number>();
  return (
    <div className="plot" style={{ position: 'relative' }} data-testid="run-scatter">
      <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label="measured runs by load and tail goodput">
        {[0, 0.5, 1].map((g) => (
          <g key={g}>
            <line x1={L} x2={W - R} y1={y(g)} y2={y(g)} stroke="var(--line)" />
            <text className="tick" x={L - 10} y={y(g) + 4} textAnchor="end">{g === 1 ? '100%' : g === 0.5 ? '50%' : '0'}</text>
          </g>
        ))}
        {ticks.map((v) => (
          <text key={v} className="tick" x={x(v)} y={H - B + 18} textAnchor="middle">{v.toFixed(1)}x</text>
        ))}
        {frontier != null && frontier >= minX && frontier <= maxX && (
          <g>
            <line x1={x(frontier)} x2={x(frontier)} y1={T} y2={H - B} stroke="var(--red)" strokeDasharray="3 4" />
            <text className="tick" x={x(frontier) + 6} y={T + 10} style={{ fill: 'var(--red-ink)' }}>edge trace min {frontier}x</text>
          </g>
        )}
        <text className="axis-title" x={L + (W - L - R) / 2} y={H - 6} textAnchor="middle">offered load, multiple of the baseline run</text>
        <text className="axis-title" transform={`translate(14 ${T + (H - T - B) / 2}) rotate(-90)`} textAnchor="middle">{trialMode ? 'lowest goodput in the trial' : 'goodput, last 10 s'}</text>
        {pts.map((r) => {
          const key = `${r.load_x!.toFixed(2)}-${gv(r).toFixed(2)}`;
          const n = seen.get(key) ?? 0;
          seen.set(key, n + 1);
          const cx = x(r.load_x!) + (n % 2 === 0 ? 1 : -1) * Math.ceil(n / 2) * 9;
          const cy = y(gv(r));
          const fixed = r.trial ? r.trial.kind.startsWith('verify') : r.phase === 'VERIFY';
          const col = r.trial?.infra_invalid ? 'var(--text-3)' : trialMode ? verdictColor(r.trial?.verdict) : r.stats.goodput_tail >= 0.9 ? 'var(--green)' : r.stats.goodput_tail >= 0.5 ? 'var(--amber)' : 'var(--red)';
          return (
            <g key={r.id}>
              {selected === r.id && <circle cx={cx} cy={cy} r={11} fill="none" stroke="var(--text)" strokeOpacity={0.5} />}
              <circle
                className="dot"
                cx={cx}
                cy={cy}
                r={5.5}
                fill={fixed ? 'var(--surface)' : col}
                stroke={col}
                strokeWidth={fixed ? 2 : 0}
                onMouseEnter={() => setHover(r)}
                onMouseLeave={() => setHover(null)}
                onClick={() => onSelect?.(r.id)}
              >
                <title>{shortRun(r.id, r.started_at)}</title>
              </circle>
            </g>
          );
        })}
      </svg>
      {hover && (
        <div className="tip" style={{ left: `${(x(hover.load_x!) / W) * 100}%`, top: `${(y(gv(hover)) / H) * 100}%`, transform: 'translate(12px, -110%)' }}>
          <div style={{ fontWeight: 600 }}>{shortRun(hover.id, hover.started_at)}</div>
          <div className="faint">
            {hover.trial ? `${humanClass(hover.trial.verdict)} · ` : `${hover.phase?.toLowerCase()} · `}{fmtLoad(hover.load_x)} · tail goodput {fmtPct(hover.stats.goodput_tail)} · min {fmtPct(hover.stats.goodput_min)}
          </div>
        </div>
      )}
      <div className="legend">
        {trialMode && <span>color: judge verdict</span>}
        <span><i style={{ background: 'var(--text-2)', borderRadius: '50%' }} />before fix (baseline, test, trace)</span>
        <span><i style={{ border: '2px solid var(--text-2)', borderRadius: '50%' }} />verify run, fix applied</span>
      </div>
    </div>
  );
}
