import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';
import { VerifyPanel, VerifyTrials } from './FindingPage';
import type { RunInfo } from '../lib/api';

const stats = { rows: 200, offered_rps_mean: 140, goodput_min: 0, goodput_median: 0, goodput_tail: 0, p99_ms_median: 50, first_collapse_t: 40 };
function run(id: string, n: number, kind: string, verdict: string, tail = 0): RunInfo {
  return {
    id, start_s: n * 100, baseline: false, load_x: 1.5, stats: { ...stats, goodput_tail: tail, goodput_min: tail },
    trial: { n, kind, hypothesis_id: 'h', seed: 1, trigger_on: true, surge: 1.5, load_L: 1, trigger_s: 60, verdict, reason: '', events: [], infra_invalid: false, wall_s: 200, hysteresis_probe: false, entry_restarts: 0, complete: true },
  };
}

describe('VerifyPanel', () => {
  it('counts the repeats that ran, not the planned three, when VERIFY stops at the first bad one', () => {
    const runs = [run('050-verify_trigger', 50, 'verify_trigger', 'CRASH_LOOP'), run('055-verify_trigger', 55, 'verify_trigger', 'CRASH_LOOP')];
    render(<VerifyPanel runs={runs} verify={{ accepted: false, reason: 'bad verdict still in 1 of 1 repeats', fix_status: 'applied', bad_repeats: 1, repeats: 3, trials: [55], before: { baseline_goodput: 1 }, after: { baseline_goodput: 1 }, edge_moved: false }} />);
    expect(screen.getByText('Fix rejected')).toBeInTheDocument();
    expect(screen.getByText('1 of 1')).toBeInTheDocument();
    expect(screen.getByText(/3 planned/)).toBeInTheDocument();
  });
  it('shows the re-trace and edge move of an accepted fix', () => {
    render(<VerifyPanel verify={{ accepted: true, reason: '0 of 3 bad after fix', fix_status: 'applied', bad_repeats: 0, repeats: 3, trials: [31, 32, 33, 34, 35], retrace_lever: 'duration_s', retrace_probe: 87.5, retrace_verdict: 'STABLE', edge_before: 11, edge_after_lower_bound: 87.5, edge_moved: true }} />);
    expect(screen.getByText('Fix accepted')).toBeInTheDocument();
    expect(screen.getByText('11 to 87.5')).toBeInTheDocument();
    expect(screen.getByText('87.5')).toBeInTheDocument();
  });
});

describe('VerifyTrials', () => {
  it('lists confirming trials before and counted verify trials after, not earlier rounds', () => {
    const runs = [run('003-trigger', 3, 'trigger', 'METASTABLE_LOAD_RECOVERABLE', 1), run('025-verify_trigger', 25, 'verify_trigger', 'METASTABLE_LOAD_RECOVERABLE', 1), run('031-verify_trigger', 31, 'verify_trigger', 'STABLE', 1)];
    render(<VerifyTrials runs={runs} before={new Set(['003-trigger'])} after={new Set(['031-verify_trigger'])} keyRun="003-trigger" />);
    const rows = screen.getByTestId('verify-trials').querySelectorAll('tbody tr');
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain('before, key');
    expect(rows[1].textContent).toContain('after');
    expect(rows[1].textContent).toContain('Stable');
  });
});
