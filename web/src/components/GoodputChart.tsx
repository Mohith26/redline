// GoodputChart: the single goodput line under the topology. Draws the
// judge's protocol windows as bands, an optional overlay series (the fix
// run), and a playhead that can be dragged to scrub.

import { useEffect, useRef, useState } from 'react';
import type { ReplayEvent } from '../types/replay';

export interface GoodputChartProps {
  series: [number, number][];
  overlay?: [number, number][] | null;
  overlayLabel?: string;
  events?: ReplayEvent[];
  showBands?: boolean;
  duration?: number;
  time?: number | null;
  onScrub?: (t: number) => void;
  height?: number;
}

const PAD_L = 40;
const PAD_R = 12;
const PAD_T = 22;
const PAD_B = 22;

export function GoodputChart({
  series,
  overlay,
  overlayLabel,
  events = [],
  showBands = true,
  duration,
  time,
  onScrub,
  height = 150,
}: GoodputChartProps) {
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const [w, setW] = useState(800);
  const dragging = useRef(false);

  useEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setW(Math.max(200, el.getBoundingClientRect().width)));
    ro.observe(el);
    setW(Math.max(200, el.getBoundingClientRect().width));
    return () => ro.disconnect();
  }, []);

  const tMax = Math.max(1, duration ?? (series.length ? series[series.length - 1][0] : 1), overlay?.length ? overlay[overlay.length - 1][0] : 0);
  const iw = w - PAD_L - PAD_R;
  const ih = height - PAD_T - PAD_B;
  const x = (t: number) => PAD_L + (t / tMax) * iw;
  const y = (g: number) => PAD_T + (1 - g) * ih;

  const path = (s: [number, number][]) =>
    s.map(([t, g], i) => `${i === 0 ? 'M' : 'L'}${x(t).toFixed(1)},${y(g).toFixed(1)}`).join('');
  const area = (s: [number, number][]) =>
    s.length ? `${path(s)}L${x(s[s.length - 1][0]).toFixed(1)},${y(0)}L${x(s[0][0]).toFixed(1)},${y(0)}Z` : '';

  const toT = (clientX: number) => {
    const r = wrapRef.current!.getBoundingClientRect();
    return Math.max(0, Math.min(tMax, ((clientX - r.left - PAD_L) / iw) * tMax));
  };

  const cur = time != null ? valueAt(series, time) : null;
  const bands = events.filter((e) => e.band_end_t != null && e.band_end_t > e.t);

  return (
    <div className="chart" ref={wrapRef}>
      <svg
        width="100%"
        height={height}
        viewBox={`0 0 ${w} ${height}`}
        role="img"
        aria-label="goodput over time"
        onPointerDown={(e) => {
          if (!onScrub) return;
          dragging.current = true;
          (e.target as Element).setPointerCapture?.(e.pointerId);
          onScrub(toT(e.clientX));
        }}
        onPointerMove={(e) => {
          if (dragging.current && onScrub) onScrub(toT(e.clientX));
        }}
        onPointerUp={() => (dragging.current = false)}
      >
        <defs>
          <linearGradient id="gp-fill" x1="0" x2="0" y1="0" y2="1">
            <stop offset="0" stopColor="var(--text)" stopOpacity="0.14" />
            <stop offset="1" stopColor="var(--text)" stopOpacity="0" />
          </linearGradient>
        </defs>
        {showBands &&
          bands.map((b, i) => {
            const trig = b.kind === 'trigger_on';
            const fill = trig ? 'var(--red-soft)' : b.kind === 'trigger_off' ? 'var(--band-rec)' : 'var(--band-base)';
            return (
              <g key={i}>
                <rect x={x(b.t)} y={PAD_T - 6} width={Math.max(0, x(b.band_end_t!) - x(b.t))} height={ih + 6} fill={fill} rx={4} />
                <text className="band-label" x={x(b.t) + 6} y={PAD_T - 10}>
                  {bandLabel(b.label ?? b.kind, x(b.band_end_t!) - x(b.t))}
                </text>
                {trig && <line x1={x(b.t)} x2={x(b.t)} y1={PAD_T - 6} y2={PAD_T + ih} stroke="var(--red)" strokeOpacity={0.5} strokeDasharray="2 3" />}
              </g>
            );
          })}
        {[0, 0.5, 1].map((g) => (
          <g key={g}>
            <line x1={PAD_L} x2={w - PAD_R} y1={y(g)} y2={y(g)} stroke="var(--line)" />
            <text className="axis-label" x={PAD_L - 8} y={y(g) + 4} textAnchor="end">
              {g === 1 ? '100%' : g === 0.5 ? '50%' : '0'}
            </text>
          </g>
        ))}
        <text className="axis-label" x={w - PAD_R} y={height - 4} textAnchor="end">
          {Math.round(tMax)} s
        </text>
        <text className="axis-label" x={PAD_L} y={height - 4}>
          0 s
        </text>
        {series.length > 1 && <path d={area(series)} fill="url(#gp-fill)" />}
        {overlay && overlay.length > 1 && (
          <path d={path(overlay)} fill="none" stroke="var(--green)" strokeWidth={2} strokeDasharray="5 4" strokeLinejoin="round" />
        )}
        {series.length > 1 && <path d={path(series)} fill="none" stroke="var(--text)" strokeWidth={2} strokeLinejoin="round" />}
        {time != null && (
          <g>
            <line x1={x(time)} x2={x(time)} y1={PAD_T - 6} y2={PAD_T + ih} stroke="var(--text-2)" strokeWidth={1} />
            {cur != null && <circle cx={x(time)} cy={y(cur)} r={4.5} fill="var(--bg)" stroke="var(--text)" strokeWidth={2} />}
          </g>
        )}
        {overlay && overlayLabel && overlay.length > 1 && (
          <text className="band-label" x={w - PAD_R} y={y(overlay[overlay.length - 1][1]) - 8} textAnchor="end" style={{ fill: 'var(--green)' }}>
            {overlayLabel}
          </text>
        )}
      </svg>
    </div>
  );
}

export function valueAt(series: [number, number][], t: number): number | null {
  if (series.length === 0) return null;
  if (t <= series[0][0]) return series[0][1];
  for (let i = 1; i < series.length; i++) {
    if (series[i][0] >= t) {
      const [t0, g0] = series[i - 1];
      const [t1, g1] = series[i];
      const a = t1 === t0 ? 0 : (t - t0) / (t1 - t0);
      return g0 + (g1 - g0) * a;
    }
  }
  return series[series.length - 1][1];
}

// bandLabel shortens a band label to fit its pixel width.
function bandLabel(label: string, px: number): string {
  if (px >= label.length * 6.6 + 12) return label;
  const first = label.split(' ')[0];
  return px >= first.length * 6.6 + 12 ? first : '';
}
