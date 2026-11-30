// EdgeMap is the 2D region plot on the Finding page. Columns are load
// multipliers (0.8x .. 1.6x by default), rows are capacity_loss (0 to 4).
// Each cell is colour-coded by verdict (stable/recovering/collapsed) and
// labelled with the compact verdict glyph. Drawn in SVG so it scales
// cleanly inside the finding article without a canvas resize dance.
//
// Why a region plot? The spec's Section 4.3 wants a reader to see at a
// glance "where the service lives" on the load x fault plane. Rectangles
// with a consistent legend are the smallest shape that communicates it.

import type { Finding } from '../lib/api';

export type Verdict = 'stable' | 'recovering' | 'collapsed';

export interface EdgeMapCell {
  load: number;
  capacity_loss: number;
  verdict: Verdict;
  // Optional reference to a run id so clicking opens that run.
  run_id?: string;
}

export interface EdgeMapProps {
  cells: EdgeMapCell[];
  highlight?: { load: number; capacity_loss: number };
  // If present, draw a crosshair at this (load, capacity_loss).
  onCellClick?: (cell: EdgeMapCell) => void;
}

const DEFAULT_LOADS = [0.8, 1.0, 1.2, 1.4, 1.6];
const DEFAULT_CAPLOSS = [0, 1, 2, 3, 4];

export function EdgeMap({ cells, highlight, onCellClick }: EdgeMapProps) {
  const loads = Array.from(new Set(cells.map((c) => c.load))).sort((a, b) => a - b);
  const capLosses = Array.from(new Set(cells.map((c) => c.capacity_loss))).sort((a, b) => a - b);
  const xs = loads.length ? loads : DEFAULT_LOADS;
  const ys = capLosses.length ? capLosses : DEFAULT_CAPLOSS;
  const W = 340;
  const H = 220;
  const padL = 36, padR = 8, padT = 8, padB = 28;
  const innerW = W - padL - padR;
  const innerH = H - padT - padB;
  const cellW = innerW / xs.length;
  const cellH = innerH / ys.length;

  const lookup = new Map<string, EdgeMapCell>();
  for (const c of cells) lookup.set(`${c.load}:${c.capacity_loss}`, c);

  return (
    <svg className="edge-map-svg" viewBox={`0 0 ${W} ${H}`} role="img" aria-label="load vs capacity loss edge map">
      {/* row labels (capacity_loss) */}
      {ys.map((y, i) => (
        <text key={`ry-${y}`} x={padL - 6} y={padT + (ys.length - 1 - i) * cellH + cellH / 2 + 3} textAnchor="end" fontSize="10" fill="var(--fg-muted)">
          -{y}
        </text>
      ))}
      {/* col labels (load) */}
      {xs.map((x, i) => (
        <text key={`cx-${x}`} x={padL + i * cellW + cellW / 2} y={H - padB + 14} textAnchor="middle" fontSize="10" fill="var(--fg-muted)">
          {x.toFixed(1)}x
        </text>
      ))}
      {/* axis titles */}
      <text x={padL + innerW / 2} y={H - 4} textAnchor="middle" fontSize="10" fill="var(--fg-dim)">
        load multiplier
      </text>
      <text x={10} y={padT + innerH / 2} textAnchor="middle" fontSize="10" fill="var(--fg-dim)" transform={`rotate(-90 10 ${padT + innerH / 2})`}>
        capacity loss
      </text>
      {/* cells */}
      {ys.map((y, yi) =>
        xs.map((x, xi) => {
          const cell = lookup.get(`${x}:${y}`);
          const verdict = cell?.verdict ?? 'stable';
          const cx = padL + xi * cellW;
          const cy = padT + (ys.length - 1 - yi) * cellH;
          return (
            <g key={`c-${x}-${y}`} onClick={() => cell && onCellClick?.(cell)} style={{ cursor: cell && onCellClick ? 'pointer' : 'default' }}>
              <rect x={cx + 1} y={cy + 1} width={cellW - 2} height={cellH - 2} rx={3} className={`edge-cell-svg v-${verdict}`} />
              <text x={cx + cellW / 2} y={cy + cellH / 2 + 3} textAnchor="middle" fontSize="11" className={`edge-glyph v-${verdict}`}>
                {glyphFor(verdict)}
              </text>
            </g>
          );
        }),
      )}
      {/* highlight crosshair */}
      {highlight && (() => {
        const xi = xs.indexOf(nearest(highlight.load, xs));
        const yi = ys.indexOf(nearest(highlight.capacity_loss, ys));
        if (xi < 0 || yi < 0) return null;
        const cx = padL + xi * cellW + cellW / 2;
        const cy = padT + (ys.length - 1 - yi) * cellH + cellH / 2;
        return (
          <g>
            <circle cx={cx} cy={cy} r={Math.min(cellW, cellH) * 0.42} fill="none" stroke="var(--accent)" strokeWidth={2} />
            <line x1={cx - 10} y1={cy} x2={cx + 10} y2={cy} stroke="var(--accent)" strokeWidth={1.5} />
            <line x1={cx} y1={cy - 10} x2={cx} y2={cy + 10} stroke="var(--accent)" strokeWidth={1.5} />
          </g>
        );
      })()}
    </svg>
  );
}

function glyphFor(v: Verdict): string {
  switch (v) {
    case 'stable': return '.';
    case 'recovering': return '~';
    case 'collapsed': return 'X';
  }
}

function nearest(value: number, choices: number[]): number {
  let best = choices[0];
  let bestD = Infinity;
  for (const c of choices) {
    const d = Math.abs(c - value);
    if (d < bestD) { bestD = d; best = c; }
  }
  return best;
}

// buildDemoCells is used by the Finding page when no real edge map is
// attached. It makes the collapse frontier visible: as you move right
// (more load) or down (more fault) the service moves through stable ->
// recovering -> collapsed. The anchor cell is picked from the finding's
// edge metadata so the highlight sits on the known failure point.
export function buildDemoCells(finding: Finding): EdgeMapCell[] {
  const loads = [0.8, 1.0, 1.2, 1.4, 1.6];
  const caps = [0, 1, 2, 3, 4];
  const out: EdgeMapCell[] = [];
  for (const load of loads) {
    for (const capacity_loss of caps) {
      // Score increases with both axes; higher score -> worse verdict.
      const score = (load - 0.8) * 1.0 + capacity_loss * 0.5;
      let verdict: Verdict = 'stable';
      if (score >= 1.8) verdict = 'collapsed';
      else if (score >= 0.9) verdict = 'recovering';
      out.push({ load, capacity_loss, verdict });
    }
  }
  // Nudge: the finding knows its own observed verdict; make sure the
  // anchor cell is at least recovering, since the finding exists.
  const anchorLoad = Number(finding.edge?.load ?? 1.4);
  const anchorCap = Number(finding.edge?.capacity_loss ?? 2);
  for (const c of out) {
    if (Math.abs(c.load - anchorLoad) < 0.05 && c.capacity_loss === anchorCap) {
      c.verdict = 'collapsed';
    }
  }
  return out;
}
