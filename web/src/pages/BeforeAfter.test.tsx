import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';
import { BeforeAfter } from './FindingPage';
import type { RunInfo } from '../lib/api';

const run = (id: string, phase: string, load_x: number, tail: number, p99: number): RunInfo => ({
  id, phase, load_x, start_s: 0, baseline: phase === 'BASELINE',
  stats: { rows: 60, offered_rps_mean: 300 * load_x, goodput_min: tail, goodput_median: tail, goodput_tail: tail, p99_ms_median: p99, first_collapse_t: -1 },
});

describe('BeforeAfter', () => {
  it('compares only measured bins and says when a side was not measured', () => {
    render(<BeforeAfter runs={[run('a', 'TEST', 1.4, 1, 80), run('b', 'VERIFY', 1.42, 1, 70), run('c', 'TRACE', 1.99, 0, 1000)]} />);
    const rows = screen.getByTestId('before-after').querySelectorAll('tbody tr');
    expect(rows).toHaveLength(2);
    expect(rows[1].textContent).toContain('2.0x');
    expect(rows[1].textContent).toContain('not measured');
  });
});
