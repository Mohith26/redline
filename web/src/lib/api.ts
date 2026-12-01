// Typed client for the Go API in internal/api. Shapes mirror the Go
// structs in rundata.go. Every value comes from run artifacts on disk.

import type { ReplayBundle, Topology, Frame } from '../types/replay';
import { readBundleFromURL } from './gzip';
import { STATIC, asset } from './env';

// STATIC_NOTE is what the static (GitHub Pages) build says wherever a
// feature needs the Go server.
export const STATIC_NOTE = 'This needs the local server. Runs locally: `redline run <target>`; see the README.';

export interface RunStats {
  rows: number;
  offered_rps_mean: number;
  goodput_min: number;
  goodput_median: number;
  goodput_tail: number;
  p99_ms_median: number;
  first_collapse_t: number;
}

export interface LeverEvent {
  at_s: number;
  wall_time?: string;
  id: string;
  name: string;
  action: string;
  ok: boolean;
  detail?: string;
  error?: string;
}

export interface SignalResult {
  signal: string;
  seen: boolean;
  detail: string;
}

export interface OOMEvent {
  at_unix: number;
  container: string;
  service: string;
  infra: boolean;
}

export interface TrialProtocol {
  WarmupEnd: number;
  BaselineEnd: number;
  VulnerableEnd: number;
  TriggerEnd: number;
  RecoveryEnd: number;
  HysteresisStart: number;
  HysteresisEnd: number;
  LoadMultiplier: number;
  RecoveryTailS: number;
  HysteresisTailS: number;
}

// TrialMeta mirrors internal/api TrialMeta: one trial as the engine
// recorded it.
export interface TrialMeta {
  n: number;
  kind: string;
  hypothesis_id: string;
  seed: number;
  trigger_on: boolean;
  surge: number;
  load_L: number;
  trigger_s: number;
  trigger?: Record<string, unknown>;
  env?: Record<string, unknown>;
  verdict: string;
  reason: string;
  metrics?: Record<string, number | boolean>;
  signals?: SignalResult[];
  events: LeverEvent[];
  oom_events?: OOMEvent[];
  infra_invalid: boolean;
  wall_s: number;
  hysteresis_probe: boolean;
  entry_restarts: number;
  trigger_band?: { on_s: number; off_s: number; levers: string[] | null; source: string };
  replicas?: number;
  protocol?: TrialProtocol;
  complete: boolean;
}

export interface RunInfo {
  id: string;
  started_at?: string;
  start_s: number;
  phase?: string;
  load_x?: number;
  stats: RunStats;
  baseline: boolean;
  trial?: TrialMeta;
}

export interface LLMCall {
  seq: number;
  role: string;
  provider: string;
  model: string;
  started_at: string;
  wall_ms: number;
  model_ms: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
  usd: number;
  ok: boolean;
  error?: string;
}

export interface LLMTotals {
  calls: number;
  completion_tokens: number;
  prompt_tokens: number;
  total_tokens: number;
  usd: number;
  wall_ms: number;
}

export interface RunLedger {
  method?: string;
  status?: string;
  llm?: string;
  model?: string;
  post_model?: string;
  wall_s?: number;
  run_budget?: number;
  test_runs_used?: number;
  total_trials?: number;
  runs_to_first_confirmation?: number;
  thresholds?: Record<string, number>;
  llm_totals?: LLMTotals;
  llm_calls?: LLMCall[] | null;
  model_calls?: { role: string; ok: boolean; error?: string; hypothesis_id?: string; dropped?: string; schema_ok?: boolean; citation_ok?: boolean }[] | null;
  outcomes?: unknown;
  candidates?: unknown;
  fix?: { status?: string; reason?: string; source?: string; files?: string[]; attempts?: { n: number; rationale?: string; error?: string; tokens: number }[]; build_wall_s?: number };
  verify?: VerifyRecord;
  check?: unknown;
}

export interface VerifyRecord {
  accepted: boolean;
  reason: string;
  fix_status: string;
  bad_repeats: number;
  repeats: number;
  trials?: number[];
  before?: Record<string, number>;
  after?: Record<string, number>;
  retrace_lever?: string;
  retrace_probe?: number;
  retrace_verdict?: string;
  edge_before?: number;
  edge_after_lower_bound?: number;
  edge_moved: boolean;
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
  status?: string;
  ledger?: RunLedger;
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
  state: 'suspected' | 'testing' | 'tested' | 'confirmed' | 'not_confirmed' | 'refuted' | 'not_tested';
  verdict?: string;
  predicted_verdict?: string;
  falsifier?: string;
  prior?: number;
  levers?: LeverStatus[];
  runs: string[];
  status?: string;
  reason?: string;
  source?: string;
  planner_added?: string[];
  claimed_signals?: string[];
  signals?: SignalResult[];
  control_runs?: string[];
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
  frontier?: (number | null)[];
  frontier_axis?: string;
  cells_measured?: number;
  cells_total?: number;
  cells_measured_shown?: number;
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
  fix?: { patch: string; status?: string; reason?: string };
  ledger?: RunLedger;
  fix_run?: string;
  fix_run_note?: string;
  verify_runs?: string[];
  earlier_verify_runs?: string[];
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

// A DataSource reads investigations either from the Go API or from a
// static demo pack exported by internal/api (web/public/bundles/<id>/), so
// a recorded investigation plays with no backend.
export interface DemoPack {
  version: number;
  investigation: Investigation;
  cards: CaseCard[];
  finding?: FindingView;
  topology: Topology;
  phase_events: PhaseMsg[] | null;
  bundles: string[] | null;
  exported_at: string;
  source: string;
}

const packCache = new Map<string, Promise<DemoPack>>();

export function loadPack(id: string): Promise<DemoPack> {
  let p = packCache.get(id);
  if (!p) {
    p = readBundleFromURL<DemoPack>(asset(`/bundles/${encodeURIComponent(id)}/pack.json.gz`));
    packCache.set(id, p);
    p.catch(() => packCache.delete(id));
  }
  return p;
}

export interface DataSource {
  demo: boolean;
  investigation: (id: string) => Promise<{ investigation: Investigation; cards: CaseCard[] }>;
  finding: (id: string) => Promise<FindingView>;
  replay: (inv: string, run?: string) => Promise<ReplayBundle>;
}

export function dataSource(demo?: string): DataSource {
  if (!demo) return { demo: false, investigation: api.investigation, finding: api.finding, replay: api.replay };
  return {
    demo: true,
    investigation: async () => {
      const p = await loadPack(demo);
      return { investigation: p.investigation, cards: p.cards };
    },
    finding: async () => {
      const p = await loadPack(demo);
      if (!p.finding) throw new ApiError(404, 'this recorded investigation has no finding');
      return p.finding;
    },
    replay: async (_inv: string, run?: string) => {
      const p = await loadPack(demo);
      const r = run ?? p.investigation.key_run;
      if (!r || !(p.bundles ?? []).includes(r)) throw new ApiError(404, `no recorded run ${r ?? ''}`);
      return readBundleFromURL<ReplayBundle>(asset(`/bundles/${encodeURIComponent(demo)}/${encodeURIComponent(r)}.replay.json.gz`));
    },
  };
}

const serverApi = {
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

// staticApi stands in for the Go API in the GitHub Pages build: anything
// that needs the server rejects with STATIC_NOTE; the bench page reads the
// results files shipped under results/ (there is no S1 matrix yet).
const noServer = <T,>(): Promise<T> => Promise.reject(new ApiError(0, STATIC_NOTE));
const staticApi: typeof serverApi = {
  investigations: () => noServer(),
  investigation: () => noServer(),
  finding: () => noServer(),
  replay: () => noServer(),
  featured: () => noServer(),
  examples: () => noServer(),
  bench: () => Promise.resolve<BenchResults>({ study: 'S1', cells: [], missing: true }),
  result: <T,>(name: string) => getJSON<T>(asset(`/results/${encodeURIComponent(name)}.json`)),
  start: () => noServer(),
};

export const api = STATIC ? staticApi : serverApi;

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

export const openLive: (id: string, h: LiveHandlers, speed?: number) => () => void = STATIC
  ? (_id, h) => {
      h.error?.(STATIC_NOTE);
      return () => {};
    }
  : openLiveServer;

function openLiveServer(id: string, h: LiveHandlers, speed?: number): () => void {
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

// openRecordedPack plays a demo pack through the same handlers as the live
// stream: phase events and per-second frames in recorded order, with idle
// stretches (builds, model calls) compressed, exactly as the server's
// recorded mode does.
export function openRecordedPack(id: string, h: LiveHandlers, speed = 20): () => void {
  let stopped = false;
  const timers: ReturnType<typeof setTimeout>[] = [];
  const sleep = (ms: number) => new Promise<void>((res) => timers.push(setTimeout(res, ms)));
  (async () => {
    let p: DemoPack;
    try {
      p = await loadPack(id);
    } catch (e) {
      h.error?.((e as Error).message);
      return;
    }
    if (stopped) return;
    h.mode?.({ mode: 'recorded', speed });
    h.investigation?.(p.investigation);
    h.topology?.(p.topology);
    h.cards?.(p.cards);
    type Item = { t: number; kind: 'phase' | 'run'; phase?: PhaseMsg; run?: RunInfo };
    const items: Item[] = [];
    (p.phase_events ?? []).forEach((ph) => items.push({ t: ph.t, kind: 'phase', phase: ph }));
    p.investigation.runs.forEach((r) => items.push({ t: r.start_s, kind: 'run', run: r }));
    items.sort((a, b) => a.t - b.t);
    let prev: number | null = null;
    for (const it of items) {
      if (stopped) return;
      if (prev != null) {
        const gap = Math.min(1200, ((it.t - prev) * 1000) / speed);
        if (gap > 0) await sleep(gap);
      }
      prev = it.t;
      if (stopped) return;
      if (it.kind === 'phase' && it.phase) {
        h.phase?.(it.phase);
        continue;
      }
      const r = it.run!;
      h.run?.(r);
      if (!(p.bundles ?? []).includes(r.id)) continue;
      let b: ReplayBundle;
      try {
        b = await readBundleFromURL<ReplayBundle>(asset(`/bundles/${encodeURIComponent(id)}/${encodeURIComponent(r.id)}.replay.json.gz`));
      } catch {
        continue;
      }
      const ticks = b.frames.length;
      const tickMs = 1000 / speed;
      for (let i = 0; i < ticks; i++) {
        if (stopped) return;
        const fr = b.frames[i];
        const entryEdge = Object.entries(fr.edges).find(([k]) => k.startsWith('gen->'));
        h.frame?.({
          run: r.id,
          i,
          t: r.start_s + i,
          goodput: b.goodput[i]?.[1] ?? 0,
          offered_rps: entryEdge?.[1].flow ?? 0,
          p99_ms: NaN,
          frame: fr,
        });
        await sleep(tickMs);
      }
      prev = r.start_s + ticks;
    }
    if (!stopped) h.done?.();
  })();
  return () => {
    stopped = true;
    timers.forEach(clearTimeout);
  };
}
