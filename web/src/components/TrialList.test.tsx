import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { TrialList } from './TrialList';
import { eventsForRun } from '../pages/InvestigationPage';
import type { RunInfo } from '../lib/api';

const stats = { rows: 100, offered_rps_mean: 120, goodput_min: 0.12, goodput_median: 1, goodput_tail: 1, p99_ms_median: 100, first_collapse_t: 37 };
const proto = { WarmupEnd: 12, BaselineEnd: 24, VulnerableEnd: 36, TriggerEnd: 85, RecoveryEnd: 164, HysteresisStart: 0, HysteresisEnd: 0, LoadMultiplier: 1.85, RecoveryTailS: 12, HysteresisTailS: 0 };
const run = (over: Partial<NonNullable<RunInfo['trial']>>): RunInfo => ({
  id: `00${over.n ?? 1}-trigger`,
  start_s: 0,
  baseline: false,
  load_x: 1.86,
  stats,
  trial: {
    n: 1, kind: 'trigger', hypothesis_id: 'h', seed: 11, trigger_on: true, surge: 1, load_L: 1.85, trigger_s: 49,
    verdict: 'COLLAPSE_RECOVERED', reason: 'collapsed during trigger window but recovered', events: [], infra_invalid: false,
    wall_s: 180, hysteresis_probe: false, entry_restarts: 0, complete: true, protocol: proto,
    trigger_band: { on_s: 36.4, off_s: 85, levers: ['L9 restart_wave'], source: 'lever events' },
    ...over,
  },
});

describe('TrialList', () => {
  it('shows verdicts, lever timing, and infra-invalid trials', () => {
    render(<TrialList runs={[run({ n: 1 }), run({ n: 2, verdict: 'STABLE', infra_invalid: true, oom_events: [{ at_unix: 1, container: 'c', service: 'rl-lb', infra: true }] })]} />);
    expect(screen.getByText('Collapse recovered')).toBeTruthy();
    expect(screen.getAllByText(/L9 restart_wave on 36.4 s to 85 s/).length).toBe(2);
    expect(screen.getByText('infra OOM, invalid')).toBeTruthy();
  });
});

describe('eventsForRun', () => {
  it('draws the trigger band from recorded lever timing', () => {
    const ev = eventsForRun(run({}), 164);
    const trig = ev.find((e) => e.kind === 'trigger_on')!;
    expect(trig.t).toBe(36.4);
    expect(trig.band_end_t).toBe(85);
  });
  it('control trials get no trigger band', () => {
    const ev = eventsForRun(run({ trigger_on: false, trigger_band: undefined }), 164);
    expect(ev.some((e) => e.kind === 'trigger_on')).toBe(false);
  });
});
