// BeforeAfter table on the Finding page. Renders every metric present
// in either `before` or `after`, formatted with sensible precision and
// a delta arrow that goes green when the fix improves and amber when it
// regresses. The direction of "better" depends on the metric name; we
// hard-code a small set.

import { formatPercent } from '../lib/format';

type Metrics = Record<string, number>;

export interface BeforeAfterProps {
  before: Metrics;
  after: Metrics;
}

// For each metric name, is a higher number "better"? Default is true.
// p99/p95/latency/errors are the exceptions where lower is better.
function higherIsBetter(name: string): boolean {
  const low = name.toLowerCase();
  if (low.includes('p99') || low.includes('p95') || low.includes('latency')) return false;
  if (low.includes('err') || low.includes('retry') || low.includes('abandon')) return false;
  return true;
}

export function BeforeAfter({ before, after }: BeforeAfterProps) {
  const keys = Array.from(new Set([...Object.keys(before), ...Object.keys(after)])).sort();
  return (
    <table className="ba" aria-label="before and after">
      <thead>
        <tr>
          <th>metric</th>
          <th>before</th>
          <th>after</th>
          <th>delta</th>
        </tr>
      </thead>
      <tbody>
        {keys.map((k) => {
          const b = before[k];
          const a = after[k];
          const delta = numberOrNull(a) != null && numberOrNull(b) != null ? (a! - b!) : null;
          const better = delta == null ? null : (higherIsBetter(k) ? delta > 0 : delta < 0);
          return (
            <tr key={k}>
              <td>{prettyKey(k)}</td>
              <td>{renderValue(k, b)}</td>
              <td>{renderValue(k, a)}</td>
              <td className={deltaClass(better, delta)}>
                {delta == null ? '-' : renderDelta(k, delta)}
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

function numberOrNull(v: unknown): number | null {
  return typeof v === 'number' && Number.isFinite(v) ? v : null;
}

function prettyKey(k: string): string {
  return k
    .replace(/_/g, ' ')
    .replace(/\bp99 ms\b/, 'p99 (ms)')
    .replace(/\bp95 ms\b/, 'p95 (ms)');
}

function renderValue(k: string, v: unknown): string {
  const num = numberOrNull(v);
  if (num == null) return v == null ? '-' : String(v);
  const low = k.toLowerCase();
  if (low === 'goodput') return formatPercent(num, 1);
  if (low.endsWith('_ms') || low.includes('latency')) return `${num.toFixed(0)} ms`;
  if (Number.isInteger(num)) return num.toString();
  return num.toFixed(2);
}

function renderDelta(k: string, delta: number): string {
  const low = k.toLowerCase();
  const sign = delta > 0 ? '+' : '';
  if (low === 'goodput') return `${sign}${(delta * 100).toFixed(1)}%`;
  if (low.endsWith('_ms') || low.includes('latency')) return `${sign}${delta.toFixed(0)} ms`;
  return `${sign}${delta.toFixed(2)}`;
}

function deltaClass(better: boolean | null, delta: number | null): string {
  if (better == null || delta == null || delta === 0) return 'delta';
  return `delta ${better ? 'delta-good' : 'delta-bad'}`;
}
