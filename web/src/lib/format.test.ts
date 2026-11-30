import { describe, it, expect } from 'vitest';

import { clamp, formatCount, formatMoney, formatPercent, formatRelative, formatSeconds } from './format';

describe('format helpers', () => {
  it('formatSeconds under a minute', () => {
    expect(formatSeconds(45)).toBe('45s');
    expect(formatSeconds(0)).toBe('0s');
    expect(formatSeconds(null)).toBe('-');
  });

  it('formatSeconds over a minute', () => {
    expect(formatSeconds(125)).toBe('2m 05s');
    expect(formatSeconds(3661)).toBe('61m 01s');
  });

  it('formatPercent handles edge cases', () => {
    expect(formatPercent(0.1234, 1)).toBe('12.3%');
    expect(formatPercent(null)).toBe('-');
    expect(formatPercent(1)).toBe('100%');
  });

  it('formatCount thousands', () => {
    expect(formatCount(950)).toBe('950');
    expect(formatCount(1500)).toBe('1.5k');
    expect(formatCount(0)).toBe('0');
    expect(formatCount(null)).toBe('-');
  });

  it('formatMoney', () => {
    expect(formatMoney(0)).toBe('$0.00');
    expect(formatMoney(0.005)).toBe('$0.00');
    expect(formatMoney(1.5)).toBe('$1.50');
    expect(formatMoney(null)).toBe('-');
  });

  it('formatRelative seconds and minutes', () => {
    const now = new Date('2026-11-30T12:00:00Z');
    expect(formatRelative('2026-11-30T11:59:30Z', now)).toBe('30s ago');
    expect(formatRelative('2026-11-30T11:55:00Z', now)).toBe('5m ago');
    expect(formatRelative(null, now)).toBe('-');
  });

  it('clamp bounds a value', () => {
    expect(clamp(5, 0, 10)).toBe(5);
    expect(clamp(-5, 0, 10)).toBe(0);
    expect(clamp(15, 0, 10)).toBe(10);
  });
});
