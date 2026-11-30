// EdgeMap renders edge_map.json exactly: one cell per grid entry, colored
// by the verdict the judge recorded there. Cells without a recorded verdict
// are drawn as "unmeasured". grid[i][j]: i indexes axes[0] (x), j axes[1] (y).

import type { EdgeMapData } from '../lib/api';

export type CellKind = 'stable' | 'recovering' | 'collapsed' | 'inconclusive' | 'unmeasured';

export function cellKind(v: string | null | undefined): CellKind {
  if (!v) return 'unmeasured';
  const s = v.toUpperCase();
  if (s === 'STABLE') return 'stable';
  if (s.startsWith('METASTABLE') || s === 'CRASH_LOOP') return 'collapsed';
  if (s === 'COLLAPSE_RECOVERED' || s === 'DEGRADED_RECOVERED') return 'recovering';
  if (s === 'INCONCLUSIVE') return 'inconclusive';
  return 'unmeasured';
}

const fill: Record<CellKind, string> = {
  stable: 'var(--green-soft)',
  recovering: 'var(--amber-soft)',
  collapsed: 'var(--red-soft)',
  inconclusive: 'url(#hatch)',
  unmeasured: 'transparent',
};
const stroke: Record<CellKind, string> = {
  stable: 'var(--green)',
  recovering: 'var(--amber)',
  collapsed: 'var(--red)',
  inconclusive: 'var(--line-strong)',
  unmeasured: 'var(--line-strong)',
};

export function EdgeMap({ data, onRun }: { data: EdgeMapData; onRun?: (run: string) => void }) {
  const [ax, ay] = data.axes;
  const xs = ax?.values ?? [];
  const ys = ay?.values ?? [];
  const W = 640;
  const H = 360;
  const L = 70;
  const B = 50;
  const T = 14;
  const R = 14;
  const cw = (W - L - R) / Math.max(1, xs.length);
  const ch = (H - T - B) / Math.max(1, ys.length);
  const counts: Record<CellKind, number> = { stable: 0, recovering: 0, collapsed: 0, inconclusive: 0, unmeasured: 0 };
  xs.forEach((_, i) => ys.forEach((_, j) => counts[cellKind(data.grid?.[i]?.[j])]++));
  let frontierX: number | null = null;
  if (data.frontier_load != null && xs.length > 1) {
    const f = data.frontier_load;
    for (let i = 0; i < xs.length - 1; i++) {
      if (f >= xs[i] && f <= xs[i + 1]) {
        frontierX = L + cw * (i + 0.5 + (f - xs[i]) / (xs[i + 1] - xs[i]));
      }
    }
  }
  return (
    <div className="plot" data-testid="edge-map">
      <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={`edge map over ${ax?.lever} and ${ay?.lever}`}>
        <defs>
          <pattern id="hatch" width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
            <rect width="7" height="7" fill="var(--surface-2)" />
            <line x1="0" y1="0" x2="0" y2="7" stroke="var(--line-strong)" strokeWidth="2" />
          </pattern>
        </defs>
        {xs.map((xv, i) =>
          ys.map((yv, j) => {
            const k = cellKind(data.grid?.[i]?.[j]);
            const x = L + i * cw;
            const y = T + (ys.length - 1 - j) * ch;
            const run = data.runs?.[i]?.[j] ?? null;
            return (
              <g key={`${i}-${j}`} data-kind={k}>
                <rect x={x + 3} y={y + 3} width={cw - 6} height={ch - 6} rx={8} fill={fill[k]} stroke={stroke[k]} strokeOpacity={k === 'unmeasured' ? 0.8 : 0.55} strokeDasharray={k === 'unmeasured' ? '4 4' : undefined}>
                  <title>{`${ax.lever}=${xv}, ${ay.lever}=${yv}: ${data.grid?.[i]?.[j] || 'unmeasured'}`}</title>
                </rect>
                {k !== 'unmeasured' && (
                  <circle
                    className="dot"
                    cx={x + cw / 2}
                    cy={y + ch / 2}
                    r={5}
                    fill={k === 'inconclusive' ? 'var(--text-3)' : stroke[k]}
                    onClick={() => run && onRun?.(run)}
                    style={{ cursor: run ? 'pointer' : 'default' }}
                  />
                )}
              </g>
            );
          }),
        )}
        {frontierX != null && (
          <g>
            <line x1={frontierX} x2={frontierX} y1={T} y2={H - B} stroke="var(--red)" strokeWidth={2} />
            <text className="tick" x={frontierX + 6} y={T + 12} style={{ fill: 'var(--red-ink)' }}>
              traced frontier {data.frontier_load!.toFixed(2)}x
            </text>
          </g>
        )}
        {xs.map((xv, i) => (
          <text key={i} className="tick" x={L + i * cw + cw / 2} y={H - B + 18} textAnchor="middle">
            {xv}
            {ax.lever === 'load' ? 'x' : ''}
          </text>
        ))}
        {ys.map((yv, j) => (
          <text key={j} className="tick" x={L - 12} y={T + (ys.length - 1 - j) * ch + ch / 2 + 4} textAnchor="end">
            {yv}
          </text>
        ))}
        <text className="axis-title" x={L + (W - L - R) / 2} y={H - 8} textAnchor="middle">
          {ax?.lever?.replace(/_/g, ' ')}
        </text>
        <text className="axis-title" transform={`translate(16 ${T + (H - T - B) / 2}) rotate(-90)`} textAnchor="middle">
          {ay?.lever?.replace(/_/g, ' ')}
        </text>
      </svg>
      <div className="legend">
        <span><i style={{ background: 'var(--green-soft)', border: '1px solid var(--green)' }} />stable {counts.stable}</span>
        <span><i style={{ background: 'var(--amber-soft)', border: '1px solid var(--amber)' }} />recovering {counts.recovering}</span>
        <span><i style={{ background: 'var(--red-soft)', border: '1px solid var(--red)' }} />collapsed, stays down {counts.collapsed}</span>
        <span><i style={{ background: 'var(--surface-3)' }} />inconclusive {counts.inconclusive}</span>
        <span><i style={{ border: '1px dashed var(--line-strong)' }} />unmeasured {counts.unmeasured}</span>
      </div>
    </div>
  );
}
