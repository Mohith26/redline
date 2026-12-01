// Number formatting. Inputs are always measured values; these helpers only
// choose precision and units.

export function fmtPct(x: number): string {
  if (!Number.isFinite(x)) return 'n/a';
  const p = x * 100;
  return `${p >= 99.95 || p < 0.05 ? p.toFixed(0) : p.toFixed(1)}%`;
}

export function fmtNum(x: number, digits = 0): string {
  if (!Number.isFinite(x)) return 'n/a';
  return x.toLocaleString('en-US', { maximumFractionDigits: digits, minimumFractionDigits: 0 });
}

export function fmtLoad(x: number | undefined): string {
  if (x == null || !Number.isFinite(x)) return 'n/a';
  return `${x.toFixed(2)}x`;
}

export function fmtDuration(s: number): string {
  if (!Number.isFinite(s) || s < 0) return 'n/a';
  s = Math.round(s);
  if (s < 60) return `${s} s`;
  const m = Math.floor(s / 60);
  const r = s % 60;
  if (m < 60) return `${m} m ${r.toString().padStart(2, '0')} s`;
  return `${Math.floor(m / 60)} h ${(m % 60).toString().padStart(2, '0')} m`;
}

export function fmtDate(iso?: string): string {
  if (!iso) return 'n/a';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString('en-US', { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
}

// shortRun turns "agg-100-1796031468067608000" into "run 100 @ 09:37:48".
export function shortRun(id: string, startedAt?: string): string {
  const tm = /^(\d{3})-([a-z_]+)$/.exec(id);
  if (tm) return `trial ${Number(tm[1])} ${tm[2].replace(/_/g, ' ')}`;
  const m = /^agg-(-?\d+)-(\d+)$/.exec(id);
  if (!m) return id;
  const when = startedAt ? new Date(startedAt) : new Date(Number(BigInt(m[2]) / 1000000n));
  const hh = when.toLocaleTimeString('en-US', { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' });
  return `run ${m[1]} at ${hh}`;
}

export function humanClass(c: string | undefined): string {
  if (!c) return '';
  return c.replace(/_/g, ' ').toLowerCase().replace(/^\w/, (s) => s.toUpperCase());
}

export function goodputColor(g: number): string {
  if (g >= 0.9) return 'var(--green)';
  if (g >= 0.5) return 'var(--amber)';
  return 'var(--red)';
}

// verdictTone maps a judge verdict class to a chip color.
export function verdictTone(v: string | undefined): '' | 'green' | 'amber' | 'red' {
  if (!v) return '';
  const s = v.toUpperCase();
  if (s === 'STABLE') return 'green';
  if (s === 'DEGRADED_RECOVERED') return 'amber';
  if (s === 'INCONCLUSIVE') return '';
  return 'red';
}

// verdictColor is the swatch color for a verdict.
export function verdictColor(v: string | undefined): string {
  const t = verdictTone(v);
  return t === 'green' ? 'var(--green)' : t === 'amber' ? 'var(--amber)' : t === 'red' ? 'var(--red)' : 'var(--text-3)';
}

export function fmtTokens(n: number | undefined): string {
  if (n == null || !Number.isFinite(n)) return 'n/a';
  return n.toLocaleString('en-US');
}

export function fmtMs(ms: number | undefined): string {
  if (ms == null || !Number.isFinite(ms)) return 'n/a';
  return ms < 1000 ? `${ms.toFixed(0)} ms` : `${(ms / 1000).toFixed(1)} s`;
}

// displayRef shows a recorded target reference without the recording
// machine's home directory: an absolute path into a checkout becomes the
// repo-relative path ("bench/targets/sinkhole"). Other refs (repo URLs,
// images) are returned as recorded.
export function displayRef(ref: string | undefined): string {
  if (!ref) return '';
  const m = /\/(bench\/targets\/[^\s]+)$/.exec(ref);
  if (m && ref.startsWith('/')) return m[1];
  return ref;
}
