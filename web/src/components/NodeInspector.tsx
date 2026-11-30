// NodeInspector pops a small panel in the live view that shows the
// current state of a single node: role, service name, state, CPU,
// inflight requests and the list of outgoing edges with their flow and
// latency. The topology canvas calls open() with the clicked node id.
//
// Rendered as plain React (not a portal) so it inherits the live-view
// layout grid. The parent controls visibility.

import type { Frame, Topology } from '../types/replay';
import { formatPercent } from '../lib/format';

export interface NodeInspectorProps {
  topology: Topology;
  frame: Frame | null;
  nodeID: string | null;
  onClose: () => void;
}

export function NodeInspector({ topology, frame, nodeID, onClose }: NodeInspectorProps) {
  if (!nodeID) return null;
  const node = topology.nodes.find((n) => n.id === nodeID);
  if (!node) return null;
  const state = frame?.nodes?.[node.id];
  const outgoing = topology.edges.filter((e) => e.from === node.id);
  const incoming = topology.edges.filter((e) => e.to === node.id);
  return (
    <div className="node-inspector" role="dialog" aria-label={`node ${node.service}`}>
      <header>
        <div>
          <strong>{node.service}</strong>
          <span className="dim" style={{ marginLeft: 8 }}>{node.id}</span>
        </div>
        <button type="button" onClick={onClose} aria-label="close" className="icon-close">
          x
        </button>
      </header>
      <dl>
        <div>
          <dt>role</dt>
          <dd>{node.role}</dd>
        </div>
        <div>
          <dt>state</dt>
          <dd className={`state-pill state-${state?.state ?? 'up'}`}>{state?.state ?? 'up'}</dd>
        </div>
        <div>
          <dt>cpu</dt>
          <dd>{formatPercent(state?.cpu, 0)}</dd>
        </div>
        <div>
          <dt>inflight</dt>
          <dd>{state?.inflight ?? 0}</dd>
        </div>
      </dl>
      <h4>outgoing</h4>
      <ul className="edge-list">
        {outgoing.length === 0 && <li className="muted">none</li>}
        {outgoing.map((e) => {
          const es = frame?.edges?.[`${e.from}->${e.to}`];
          return (
            <li key={`${e.from}->${e.to}`}>
              <span>{e.to}</span>
              <span className="dim">{formatPercent(es?.flow)}</span>
              <span className="dim">{es?.latency_ms?.toFixed(0) ?? '-'} ms</span>
            </li>
          );
        })}
      </ul>
      <h4>incoming</h4>
      <ul className="edge-list">
        {incoming.length === 0 && <li className="muted">none</li>}
        {incoming.map((e) => {
          const es = frame?.edges?.[`${e.from}->${e.to}`];
          return (
            <li key={`${e.from}->${e.to}`}>
              <span>{e.from}</span>
              <span className="dim">{formatPercent(es?.flow)}</span>
              <span className="dim">{es?.latency_ms?.toFixed(0) ?? '-'} ms</span>
            </li>
          );
        })}
      </ul>
    </div>
  );
}
