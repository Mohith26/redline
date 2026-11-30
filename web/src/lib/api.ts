// Thin client for the Go API. Returns typed values; errors are raised
// as plain Error so the page components can handle them with try/catch.

import type { ReplayBundle } from '../types/replay';

export interface InvestigationSummary {
  id: string;
  target: { kind: string; ref: string; commit?: string };
  profile: string;
  state: string;
  created_at: string;
  budget: { runs: number; llm_tokens: number; llm_usd: number };
  phase?: string;
  elapsed_s?: number;
  runs_used?: number;
  tokens?: number;
  dollars?: number;
  finding_id?: string;
}

export interface Finding {
  id: string;
  investigation_id: string;
  headline: string;
  class: string;
  mechanism: string;
  evidence: { file: string; line: number; quote: string }[];
  repro: { path: string };
  fix: {
    diff: string;
    accepted: boolean;
    before: Record<string, number>;
    after: Record<string, number>;
  };
  edge: Record<string, number>;
  replay_id: string;
  provenance: Record<string, unknown>;
}

export async function listInvestigations(): Promise<InvestigationSummary[]> {
  const res = await fetch('/api/investigations');
  if (!res.ok) throw new Error(`list: ${res.status}`);
  const body = (await res.json()) as { investigations: InvestigationSummary[] };
  return body.investigations;
}

export async function getInvestigation(id: string): Promise<InvestigationSummary> {
  const res = await fetch(`/api/investigations/${encodeURIComponent(id)}`);
  if (!res.ok) throw new Error(`investigation: ${res.status}`);
  return (await res.json()) as InvestigationSummary;
}

export async function getFinding(id: string): Promise<Finding> {
  const res = await fetch(`/api/findings/${encodeURIComponent(id)}`);
  if (!res.ok) throw new Error(`finding: ${res.status}`);
  return (await res.json()) as Finding;
}

export async function getReplay(id: string): Promise<ReplayBundle> {
  const res = await fetch(`/api/replay/${encodeURIComponent(id)}`);
  if (!res.ok) throw new Error(`replay: ${res.status}`);
  // The browser's fetch transparently gunzips Content-Encoding: gzip.
  return (await res.json()) as ReplayBundle;
}

// loadReplayFromURL is used by replay mode when no backend is available,
// e.g. a static replay bundle hosted next to the HTML.
export async function loadReplayFromURL(url: string): Promise<ReplayBundle> {
  const res = await fetch(url);
  if (!res.ok) throw new Error(`replay-static: ${res.status}`);
  return (await res.json()) as ReplayBundle;
}
