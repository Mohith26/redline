import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';
import { TopologyCanvas } from './TopologyCanvas';
import type { Topology, Frame } from '../types/replay';

const topo: Topology = {
  nodes: [
    { id: 'gen', service: 'rl-load', role: 'generator', x: 0.08, y: 0.5 },
    { id: 'edge', service: 'edge', role: 'entry', x: 0.5, y: 0.5 },
    { id: 'store', service: 'store', role: 'dependency', x: 0.92, y: 0.5 },
  ],
  edges: [
    { from: 'gen', to: 'edge' },
    { from: 'edge', to: 'store' },
  ],
};
const frame: Frame = {
  t: 3,
  nodes: { gen: { state: 'up' }, edge: { state: 'saturated' } },
  edges: { 'gen->edge': { flow: 590, latency_ms: 1000, err_pct: 100 }, 'edge->store': { flow: 282 } },
};

describe('TopologyCanvas', () => {
  it('renders a labelled canvas for the topology', () => {
    render(<TopologyCanvas topology={topo} frame={frame} />);
    const c = screen.getByTestId('topology-canvas');
    expect(c.tagName).toBe('CANVAS');
    expect(c).toHaveAttribute('aria-label', 'Topology with 3 nodes and 2 edges');
  });
  it('accepts a null frame and a particle target', () => {
    render(<TopologyCanvas topology={topo} frame={null} particleTarget={200} />);
    expect(screen.getByTestId('topology-canvas')).toBeInTheDocument();
  });
});
