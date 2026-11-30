// Thin client for the Go API. Returns typed values; errors are raised
// as plain Error so the page components can handle them with try/catch.
//
// Design: one named function per endpoint, all async, all returning
// JSON. The components never touch `fetch` directly so there is a
// single place to add retry, auth headers, telemetry, etc.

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

export interface Hypothesis {
  id: string;
  class: string;
  title: string;
  claim: string;
  evidence: { file: string; line: number; quote: string };
  state: 'suspected' | 'testing' | 'confirmed' | 'refuted';
  verdict?: string;
  finding?: string;
}

export interface Example {
  name: string;
  path: string;
  yaml: string;
  description: string;
}

export interface BenchCell {
  target: string;
  method: string;
  seed: number;
  found: boolean;
  mechanism_correct: boolean;
  runs_to_first_confirmation: number;
  wall_s: number;
  tokens: number;
  usd: number;
  false_positives: number;
  confirmed_class: string;
  hypothesis_citation: string;
}

export interface BenchResults {
  study: string;
  title: string;
  scope_note?: string;
  method_note?: string;
  cells: BenchCell[];
  note?: string;
}

export interface RunEntry {
  run_id: string;
  profile?: string;
  verdict?: string;
  goodput?: number;
  load?: number;
  path?: string;
}

export interface RunsResponse {
  investigation_id: string;
  runs: RunEntry[];
}

const JSON_HEADERS: HeadersInit = { 'content-type': 'application/json' };

async function getJSON<T>(url: string): Promise<T> {
  const res = await fetch(url);
  if (!res.ok) throw new Error(`${url}: ${res.status}`);
  return (await res.json()) as T;
}

export async function listInvestigations(): Promise<InvestigationSummary[]> {
  const body = await getJSON<{ investigations: InvestigationSummary[] }>('/api/investigations');
  return body.investigations;
}

export async function getInvestigation(id: string): Promise<InvestigationSummary> {
  return getJSON<InvestigationSummary>(`/api/investigations/${encodeURIComponent(id)}`);
}

export async function createInvestigation(target: string, profile = 'fast'): Promise<InvestigationSummary> {
  const res = await fetch('/api/investigations', {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify({ target, profile }),
  });
  if (!res.ok) throw new Error(`POST /api/investigations: ${res.status}`);
  return (await res.json()) as InvestigationSummary;
}

export async function getFinding(id: string): Promise<Finding> {
  return getJSON<Finding>(`/api/findings/${encodeURIComponent(id)}`);
}

export async function getReplay(id: string): Promise<ReplayBundle> {
  // The browser's fetch transparently gunzips Content-Encoding: gzip.
  return getJSON<ReplayBundle>(`/api/replay/${encodeURIComponent(id)}`);
}

export async function getExamples(): Promise<Example[]> {
  const body = await getJSON<{ examples: Example[] }>('/api/examples');
  return body.examples;
}

export async function getBenchResults(): Promise<BenchResults> {
  return getJSON<BenchResults>('/api/bench/results');
}

export async function getRuns(invID: string): Promise<RunsResponse> {
  return getJSON<RunsResponse>(`/api/runs/${encodeURIComponent(invID)}`);
}

export async function getHypotheses(invID: string): Promise<Hypothesis[]> {
  const body = await getJSON<{ hypotheses: Hypothesis[] }>(
    `/api/hypotheses/${encodeURIComponent(invID)}`,
  );
  return body.hypotheses;
}

// loadReplayFromURL is used by replay mode when no backend is available,
// e.g. a static replay bundle hosted next to the HTML.
export async function loadReplayFromURL(url: string): Promise<ReplayBundle> {
  const res = await fetch(url);
  if (!res.ok) throw new Error(`replay-static: ${res.status}`);
  return (await res.json()) as ReplayBundle;
}

// buildEventsURL returns the SSE URL for a given investigation. The
// server supports both /api/events?inv=<id> and /api/live/<id>; we
// prefer the query form so load balancers can route by query.
export function buildEventsURL(invID: string): string {
  return `/api/events?inv=${encodeURIComponent(invID)}`;
}
