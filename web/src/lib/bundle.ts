// checkBundle validates the parts of a replay bundle the UI depends on
// (mirrors the required fields in schemas/replay.schema.json) and throws a
// readable error otherwise.
import type { ReplayBundle } from '../types/replay';

export function checkBundle(x: unknown): ReplayBundle {
  const b = x as Partial<ReplayBundle> | null;
  if (!b || typeof b !== 'object') throw new Error('not a JSON object');
  if (b.version !== 1) throw new Error(`unsupported bundle version ${String(b.version)}`);
  if (!b.topology || !Array.isArray(b.topology.nodes) || !Array.isArray(b.topology.edges)) throw new Error('bundle has no topology');
  if (!Array.isArray(b.frames)) throw new Error('bundle has no frames');
  if (!Array.isArray(b.goodput) || b.goodput.some((p) => !Array.isArray(p) || p.length !== 2)) throw new Error('bundle goodput must be [t, g] pairs');
  if (!Array.isArray(b.events)) throw new Error('bundle has no events');
  return b as ReplayBundle;
}
