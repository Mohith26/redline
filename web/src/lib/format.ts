// Small formatting helpers used across pages. Shared so numbers look
// the same everywhere (budget rails, bench cells, before/after table).

export function formatSeconds(s: number | null | undefined): string {
  if (s == null || !Number.isFinite(s)) return '-';
  if (s < 60) return `${Math.round(s)}s`;
  const m = Math.floor(s / 60);
  const sec = Math.round(s - m * 60);
  return `${m}m ${sec.toString().padStart(2, '0')}s`;
}

export function formatPercent(p: number | null | undefined, digits = 0): string {
  if (p == null || !Number.isFinite(p)) return '-';
  return `${(p * 100).toFixed(digits)}%`;
}

export function formatCount(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n)) return '-';
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
  return String(Math.round(n));
}

export function formatMoney(usd: number | null | undefined): string {
  if (usd == null || !Number.isFinite(usd)) return '-';
  if (usd < 0.01) return '$0.00';
  return `$${usd.toFixed(2)}`;
}

export function formatRelative(iso: string | null | undefined, now = new Date()): string {
  if (!iso) return '-';
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return '-';
  const dt = Math.max(0, (now.getTime() - t) / 1000);
  if (dt < 60) return `${Math.round(dt)}s ago`;
  if (dt < 3600) return `${Math.round(dt / 60)}m ago`;
  if (dt < 86400) return `${Math.round(dt / 3600)}h ago`;
  return `${Math.round(dt / 86400)}d ago`;
}

// clamp returns v bounded to [lo, hi]. Shared to avoid Math.min/max
// chains that get hard to read in canvas code.
export function clamp(v: number, lo: number, hi: number): number {
  return Math.max(lo, Math.min(hi, v));
}
