import { describe, it, expect } from 'vitest';
import { fmtPct, fmtLoad, fmtDuration, shortRun, humanClass } from './format';

describe('format', () => {
  it('formats percentages without inventing precision', () => {
    expect(fmtPct(1)).toBe('100%');
    expect(fmtPct(0)).toBe('0%');
    expect(fmtPct(0.1950354)).toBe('19.5%');
  });
  it('formats loads and durations', () => {
    expect(fmtLoad(1.987)).toBe('1.99x');
    expect(fmtLoad(undefined)).toBe('n/a');
    expect(fmtDuration(42)).toBe('42 s');
    expect(fmtDuration(785)).toBe('13 m 05 s');
  });
  it('shortens run ids', () => {
    expect(shortRun('agg-100-1796031468067608000', '2026-11-30T09:37:48Z')).toMatch(/^run 100 at /);
    expect(shortRun('weird')).toBe('weird');
  });
  it('humanises classes', () => {
    expect(humanClass('METASTABLE_LOAD_RECOVERABLE')).toBe('Metastable load recoverable');
  });
});
