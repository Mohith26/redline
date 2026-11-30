// Typed client for the Go API in internal/api. Shapes mirror the Go
// structs in rundata.go. Every value comes from run artifacts on disk.

import type { ReplayBundle, Topology, Frame } from '../types/replay';

export interface RunStats {
  rows: number;
  offered_rps_mean: number;
  goodput_min: number;
  goodput_median: number;
  goodput_tail: number;
  p99_ms_median: number;
  first_collapse_t: number;
}

export interface RunInfo {
  id: string;
  started_at?: string;
  start_s: number;
  phase?: string;
  load_x?: number;
  stats: RunStats;
  baseline: boolean;
}

export interface PhaseSpan {
  name: string;
  start: string;
  end?: string;
  start_s: number;
  end_s?: number;
}

export interface Investigation {
  id: string;
  target: string;
  target_ref: string;
  profile?: string;
  seed?: number;
  state: string;
  created_at?: string;
  budget?: { runs?: number; llm_tokens?: number; llm_usd?: number };
  phases: PhaseSpan[];
  elapsed_s: number;
  runs: RunInfo[];
  baseline_rps?: number;
  finding_id?: string;
  headline?: string;
  confirmed?: boolean;
  key_run?: string;
  done: boolean;
}

export interface Excerpt {
  start_line: number;
  lines: string[];
  source: string;
  quote_matches: boolean;
}

export interface Evidence {
  file: string;
  line: number;
  quote: string;
  excerpt?: Excerpt;
}

export interface LeverStatus {
  id: string;
  name: string;
  class: string;
  applied?: boolean;
}

export interface CaseCard {
  id: string;
  class: string;
  author?: string;
  claim: string;
  evidence: Evidence[] | null;
  state: 'suspected' | 'testing' | 'tested' | 'confirmed' | 'not_confirmed';
  verdict?: string;
  predicted_verdict?: string;
  falsifier?: string;
  prior?: number;
  levers?: LeverStatus[];
  runs: string[];
}

export interface HeadlinePart {
  text: string;
  run?: string;
  note?: string;
}

export interface EdgeMapAxis {
  lever: string;
  min?: number;
  max?: number;
  steps?: number;
  values: number[];
}

export interface EdgeMapData {
  axes: EdgeMapAxis[];
  grid: (string | null)[][];
  runs?: (string | null)[][];
  target?: string;
  frontier_load?: number;
  downgraded?: boolean;
  note?: string;
  ts?: string;
}

export interface FindingView {
  investigation: Investigation;
  finding: Record<string, unknown> & {
    id: string;
    headline: string;
    confirmed?: boolean;
    confirmations?: unknown[];
    mechanism_paragraph?: string;
    redline_tuple?: Record<string, unknown>;
  };
  headline_parts: HeadlinePart[] | null;
  cards: CaseCard[];
  baseline_verdict?: {
    Class: string;
    Reason: string;
    Thresholds: Record<string, number>;
    Metrics: Record<string, number | boolean>;
  };
  edge_trace?: Record<string, unknown>;
  edge_map?: EdgeMapData;
  verify?: Record<string, unknown>;
  repro?: { path: string; scenario: unknown; command: string };
  fix?: { patch: string };
  fix_run?: string;
  fix_run_note?: string;
  provenance: Record<string, unknown>;
}

export interface Example {
  name: string;
  path: string;
  description: string;
}

export interface BenchCell {
  target: string;
  method: string;
  seed: number;
  found: boolean;
  mechanism_correct?: boolean;
  runs_to_first_confirmation?: number;
  wall_s?: number;
  tokens?: number;
  usd?: number;
  false_positives?: number;
  confirmed_class?: string;
  hypothesis_citation?: string;
}

export interface BenchResults {
  study: string;
  title?: string;
  cells: BenchCell[];
  ts?: string;
  missing?: boolean;
  links?: Record<string, { id: string; how: 'recorded' | 'matched' }>;
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function getJSON<T>(url: string): Promise<T> {
  const res = await fetch(url);
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`;
    try {
      const body = await res.json();
      if (body && typeof body.error === 'string') msg = body.error;
    } catch {
      /* not JSON */
    }
    throw new ApiError(res.status, msg);
  }
  return (await res.json()) as T;
}

export const api = {
  investigations: () => getJSON<{ investigations: Investigation[]; runs_dir_set: boolean }>('/api/investigations'),
  investigation: (id: string) =>
    getJSON<{ investigation: Investigation; cards: CaseCard[] }>(`/api/investigations/${encodeURIComponent(id)}`),
  finding: (id: string) => getJSON<FindingView>(`/api/findings/${encodeURIComponent(id)}`),
  replay: (inv: string, run?: string) =>
    getJSON<ReplayBundle>(`/api/replay/${encodeURIComponent(inv)}${run ? `?run=${encodeURIComponent(run)}` : ''}`),
  featured: () => getJSON<{ id: string; target: string; reason: string }>('/api/featured'),
  examples: () => getJSON<{ examples: Example[] }>('/api/examples'),
  bench: () => getJSON<BenchResults>('/api/bench/results'),
  result: <T,>(name: string) => getJSON<T>(`/api/results/${encodeURIComponent(name)}`),
  start: async (target: string, profile: string): Promise<{ id: string }> => {
    const res = await fetch('/api/investigations', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ target, profile }),
    });
    const body = await res.json().catch(() => ({}));
    if (!res.ok) throw new ApiError(res.status, body.error || `${res.status} ${res.statusText}`);
    return body as { id: string };
  },
};

// SSE payloads from internal/api/live.go.
export interface PhaseMsg {
  name: string;
  kind: string;
  at: string;
  t: number;
}

export interface FrameMsg {
  run: string;
  i: number;
  t: number;
  goodput: number;
  offered_rps: number;
  p99_ms: number;
  frame: Frame;
}

export interface LiveHandlers {
  mode?: (m: { mode: 'live' | 'recorded'; speed?: number }) => void;
  investigation?: (inv: Investigation) => void;
  topology?: (t: Topology) => void;
  cards?: (c: CaseCard[]) => void;
  phase?: (p: PhaseMsg) => void;
  run?: (r: RunInfo) => void;
  frame?: (f: FrameMsg) => void;
  done?: () => void;
  error?: (msg: string) => void;
}

export function openLive(id: string, h: LiveHandlers, speed?: number): () => void {
  const url = `/api/live/${encodeURIComponent(id)}${speed ? `?speed=${speed}` : ''}`;
  const es = new EventSource(url);
  let finished = false;
  const on = <T,>(name: string, fn?: (v: T) => void) => {
    es.addEventListener(name, (ev) => {
      if (!fn) return;
      try {
        fn(JSON.parse((ev as MessageEvent).data) as T);
      } catch {
        /* ignore malformed */
      }
    });
  };
  on('mode', h.mode);
  on('investigation', h.investigation);
  on('topology', h.topology);
  on('cards', h.cards);
  on('phase', h.phase);
  on('run', h.run);
  on('frame', h.frame);
  es.addEventListener('done', () => {
    finished = true;
    es.close();
    h.done?.();
  });
  es.onerror = () => {
    if (finished) return;
    es.close();
    h.error?.('the live stream closed before the investigation finished');
  };
  return () => {
    finished = true;
    es.close();
  };
}
