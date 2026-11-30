// TypeScript mirrors of schemas/replay.schema.json. Hand-written.
// Keep this file in sync with the JSON Schema; the Go reader validates
// against the same schema on the wire, so a mismatch here surfaces as
// a decoding error.

export type Role = 'entry' | 'replica' | 'dependency' | 'lb' | 'generator';
export type NodeStateKind = 'up' | 'down' | 'hang' | 'restart' | 'saturated';

export interface TopologyNode {
  id: string;
  service: string;
  role: Role;
  x?: number;
  y?: number;
}

export interface TopologyEdge {
  from: string;
  to: string;
  proto?: string;
}

export interface Topology {
  nodes: TopologyNode[];
  edges: TopologyEdge[];
}

export interface NodeFrameState {
  state?: NodeStateKind;
  cpu?: number;
  inflight?: number;
}

export interface EdgeFrameState {
  flow?: number;
  latency_ms?: number;
  err_pct?: number;
}

export interface Frame {
  t: number;
  nodes: Record<string, NodeFrameState>;
  edges: Record<string, EdgeFrameState>;
}

export interface ReplayEvent {
  t: number;
  kind: string;
  band_end_t?: number;
  label?: string;
}

export interface ReplayBundle {
  version: 1;
  run_id: string;
  topology: Topology;
  tick_hz: number;
  frames: Frame[];
  goodput: [number, number][];
  events: ReplayEvent[];
}

// The edge-state map in each frame is keyed by "from->to".
export function edgeKey(from: string, to: string): string {
  return `${from}->${to}`;
}
