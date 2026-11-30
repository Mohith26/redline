import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';
import { EdgeMap, cellKind } from './EdgeMap';

describe('EdgeMap', () => {
  it('maps recorded verdicts to cell kinds and never invents one', () => {
    expect(cellKind('STABLE')).toBe('stable');
    expect(cellKind('METASTABLE_STUCK')).toBe('collapsed');
    expect(cellKind('COLLAPSE_RECOVERED')).toBe('recovering');
    expect(cellKind('INCONCLUSIVE')).toBe('inconclusive');
    expect(cellKind('')).toBe('unmeasured');
    expect(cellKind(null)).toBe('unmeasured');
  });
  it('renders exactly the recorded grid, with missing cells as unmeasured', () => {
    const { container } = render(
      <EdgeMap
        data={{
          axes: [
            { lever: 'load', values: [1, 1.5, 2] },
            { lever: 'capacity_loss', values: [0, 2] },
          ],
          grid: [
            ['STABLE', 'INCONCLUSIVE'],
            ['METASTABLE', null],
          ],
          frontier_load: 1.25,
        }}
      />,
    );
    const kinds = Array.from(container.querySelectorAll('g[data-kind]')).map((g) => g.getAttribute('data-kind'));
    expect(kinds).toEqual(['stable', 'inconclusive', 'collapsed', 'unmeasured', 'unmeasured', 'unmeasured']);
    expect(screen.getByText(/unmeasured 3/)).toBeInTheDocument();
    expect(screen.getByText(/traced frontier 1.25x/)).toBeInTheDocument();
  });
});
