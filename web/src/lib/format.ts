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
  if (s < 60) return `${s.toFixed(0)} s`;
  const m = Math.floor(s / 60);
  const r = Math.round(s % 60);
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
