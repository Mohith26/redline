import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';

import { TopologyCanvas } from './TopologyCanvas';
import type { Topology, Frame } from '../types/replay';

const topo: Topology = {
  nodes: [
    { id: 'a', service: 'svc-a', role: 'lb' },
    { id: 'b', service: 'svc-b', role: 'replica' },
    { id: 'c', service: 'svc-c', role: 'dependency' },
  ],
  edges: [
    { from: 'a', to: 'b' },
    { from: 'b', to: 'c' },
  ],
};

const frame: Frame = {
  t: 1,
  nodes: {
    a: { state: 'up', cpu: 0.3 },
    b: { state: 'saturated', cpu: 0.9 },
    c: { state: 'up', cpu: 0.4 },
  },
  edges: {
    'a->b': { flow: 0.9 },
    'b->c': { flow: 0.4 },
  },
};

describe('TopologyCanvas', () => {
  it('renders a canvas with 3 nodes + 2 edges without crashing', () => {
    render(<TopologyCanvas topology={topo} frame={frame} particleCount={20} />);
    const canvas = screen.getByTestId('topology-canvas');
    expect(canvas).toBeInTheDocument();
    expect(canvas.tagName).toBe('CANVAS');
  });

  it('accepts an empty frame', () => {
    render(<TopologyCanvas topology={topo} frame={null} particleCount={10} />);
    expect(screen.getByTestId('topology-canvas')).toBeInTheDocument();
  });
});
