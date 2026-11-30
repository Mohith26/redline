// BenchPage renders the method x target dot plot. Reads the real
// results from /api/bench/results (which the Go server loads from
// results/S1.json). When S1.json is missing the server returns an
// empty cells array and we render a "no runs yet" explainer instead.
//
// Each dot = one bench cell (target, method, seed). Green means the
// planted bug was both found and the mechanism was correct; amber
// means "found, mechanism wrong"; grey means "missed". Clicking a dot
// opens the finding associated with that cell (today: /finding/demo,
// since per-cell replay bundles aren't yet persisted).

import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';

import { getBenchResults } from '../lib/api';
import type { BenchCell, BenchResults } from '../lib/api';
import { Sparkline } from '../components/Sparkline';
import { formatSeconds } from '../lib/format';

type DotStatus = 'found-correct' | 'found-wrong' | 'missed' | 'unknown';

interface CellGroup {
  target: string;
  method: string;
  dots: { cell: BenchCell; status: DotStatus }[];
}

export function BenchPage() {
  const nav = useNavigate();
  const [data, setData] = useState<BenchResults | null>(null);
  const [err, setErr] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    getBenchResults()
      .then((r) => !cancelled && setData(r))
      .catch((e) => !cancelled && setErr((e as Error).message));
  }, []);

  const groups = useMemo(() => groupCells(data?.cells ?? []), [data]);
  const targets = useMemo(() => uniqueSorted(groups.map((g) => g.target)), [groups]);
  const methods = useMemo(() => uniqueSorted(groups.map((g) => g.method)), [groups]);

  const summary = useMemo(() => summaryStats(data?.cells ?? []), [data]);

  return (
    <div className="wide bench-page">
      <h1 className="page-title">bench</h1>
      <p className="muted" style={{ marginTop: 0, marginBottom: 24 }}>
        One dot per seed. Green = planted bug confirmed with correct mechanism. Amber = confirmed
        with a different mechanism. Grey = missed. Read from{' '}
        <span className="inline-code">results/S1.json</span>.
      </p>
      {err && (
        <div className="muted" style={{ marginBottom: 20, fontSize: 12 }}>
          failed to load bench results: {err}
        </div>
      )}

      {data && (
        <div className="bench-summary">
          <div className="summary-card">
            <div className="label">cells</div>
            <div className="value">{summary.cells}</div>
          </div>
          <div className="summary-card">
            <div className="label">found</div>
            <div className="value">{summary.found}</div>
          </div>
          <div className="summary-card">
            <div className="label">mechanism correct</div>
            <div className="value">{summary.mechanism_correct}</div>
          </div>
          <div className="summary-card">
            <div className="label">wall time total</div>
            <div className="value">{formatSeconds(summary.total_wall_s)}</div>
          </div>
          <div className="summary-card">
            <div className="label">llm spend</div>
            <div className="value">${summary.total_usd.toFixed(2)}</div>
          </div>
        </div>
      )}

      {data && targets.length > 0 && (
        <div className="dotplot" role="table" aria-label="bench dot plot">
          <div></div>
          {methods.map((m) => (
            <div key={m} className="header">
              {m}
            </div>
          ))}
          {targets.map((target) => (
            <div key={target} style={{ display: 'contents' }}>
              <div className="row-label">{target}</div>
              {methods.map((method) => {
                const g = groups.find((gr) => gr.target === target && gr.method === method);
                return (
                  <div key={`${target}-${method}`} className="cell">
                    {g == null || g.dots.length === 0 ? (
                      <span className="dim">-</span>
                    ) : (
                      g.dots.map((d, i) => (
                        <button
                          key={i}
                          type="button"
                          className={`dot dot-${d.status}`}
                          title={cellTooltip(d.cell)}
                          onClick={() => nav('/finding/demo')}
                          aria-label={`${target} / ${method} / seed ${d.cell.seed}`}
                        />
                      ))
                    )}
                  </div>
                );
              })}
            </div>
          ))}
        </div>
      )}

      {data && (data.cells ?? []).length === 0 && (
        <div className="muted">
          No bench results on disk yet. Run{' '}
          <span className="inline-code">redline bench</span> or place a{' '}
          <span className="inline-code">results/S1.json</span> file at the project root.
        </div>
      )}

      {data && (
        <section className="bench-rows" aria-label="per-target detail">
          <h3>per target</h3>
          <table className="bench-table">
            <thead>
              <tr>
                <th>target</th>
                <th>runs</th>
                <th>found</th>
                <th>mech ok</th>
                <th>wall</th>
                <th>trend</th>
              </tr>
            </thead>
            <tbody>
              {targets.map((target) => {
                const cells = (data.cells ?? []).filter((c) => c.target === target);
                const found = cells.filter((c) => c.found).length;
                const mech = cells.filter((c) => c.mechanism_correct).length;
                const wall = cells.reduce((acc, c) => acc + c.wall_s, 0);
                const trend = cells.map((c) => c.wall_s);
                return (
                  <tr key={target}>
                    <td><strong>{target}</strong></td>
                    <td>{cells.length}</td>
                    <td>{found}</td>
                    <td>{mech}</td>
                    <td>{formatSeconds(wall)}</td>
                    <td><Sparkline values={trend} /></td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </section>
      )}

      {data && (
        <footer className="bench-footer muted" style={{ marginTop: 32, fontSize: 12 }}>
          <div><strong>{data.title}</strong></div>
          {data.scope_note && <div>{data.scope_note}</div>}
          {data.method_note && <div>{data.method_note}</div>}
          {data.note && <div>{data.note}</div>}
        </footer>
      )}
    </div>
  );
}

function groupCells(cells: BenchCell[]): CellGroup[] {
  const out: Record<string, CellGroup> = {};
  for (const c of cells) {
    const key = `${c.target}::${c.method}`;
    const status: DotStatus = c.found
      ? c.mechanism_correct
        ? 'found-correct'
        : 'found-wrong'
      : 'missed';
    if (!out[key]) out[key] = { target: c.target, method: c.method, dots: [] };
    out[key].dots.push({ cell: c, status });
  }
  return Object.values(out);
}

function uniqueSorted<T>(arr: T[]): T[] {
  const set = new Set<T>();
  for (const x of arr) set.add(x);
  return Array.from(set).sort();
}

function cellTooltip(c: BenchCell): string {
  const parts = [
    `${c.target} / ${c.method} / seed ${c.seed}`,
    `wall: ${c.wall_s.toFixed(0)}s`,
  ];
  if (c.confirmed_class) parts.push(`class: ${c.confirmed_class}`);
  if (c.hypothesis_citation) parts.push(`citation: ${c.hypothesis_citation}`);
  return parts.join('\n');
}

function summaryStats(cells: BenchCell[]) {
  const total_wall_s = cells.reduce((acc, c) => acc + c.wall_s, 0);
  const total_usd = cells.reduce((acc, c) => acc + (c.usd || 0), 0);
  const found = cells.filter((c) => c.found).length;
  const mechanism_correct = cells.filter((c) => c.mechanism_correct).length;
  return { cells: cells.length, found, mechanism_correct, total_wall_s, total_usd };
}
