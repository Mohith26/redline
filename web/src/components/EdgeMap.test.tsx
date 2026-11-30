import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';

import { EdgeMap, buildDemoCells } from './EdgeMap';
import type { Finding } from '../lib/api';

const finding: Finding = {
  id: 'f1',
  investigation_id: 'i1',
  headline: 'h',
  class: 'lock_contention',
  mechanism: 'm',
  evidence: [],
  repro: { path: 'p' },
  fix: { diff: '', accepted: true, before: {}, after: {} },
  edge: { load: 1.4, capacity_loss: 2 },
  replay_id: 'r1',
  provenance: {},
};

describe('EdgeMap', () => {
  it('renders a region plot with axis labels', () => {
    const cells = buildDemoCells(finding);
    const { container } = render(
      <EdgeMap cells={cells} highlight={{ load: 1.4, capacity_loss: 2 }} />,
    );
    const svg = container.querySelector('svg');
    expect(svg).toBeInTheDocument();
    // Axis titles are rendered.
    expect(screen.getByText(/load multiplier/i)).toBeInTheDocument();
    expect(screen.getByText(/capacity loss/i)).toBeInTheDocument();
  });

  it('buildDemoCells marks the anchor cell as collapsed', () => {
    const cells = buildDemoCells(finding);
    const anchor = cells.find((c) => Math.abs(c.load - 1.4) < 0.01 && c.capacity_loss === 2);
    expect(anchor?.verdict).toBe('collapsed');
  });

  it('buildDemoCells spans the default 5x5 grid', () => {
    const cells = buildDemoCells(finding);
    expect(cells.length).toBe(25);
    const loads = new Set(cells.map((c) => c.load));
    expect(loads.size).toBe(5);
  });
});
