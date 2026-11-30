import { describe, it, expect } from 'vitest';

import { isGzip } from './gzip';

describe('isGzip', () => {
  it('detects the gzip magic', () => {
    expect(isGzip(new Uint8Array([0x1f, 0x8b, 0x08, 0x00]))).toBe(true);
  });

  it('rejects anything else', () => {
    expect(isGzip(new Uint8Array([0x7b, 0x22]))).toBe(false); // "{"
    expect(isGzip(new Uint8Array([0x00]))).toBe(false);
    expect(isGzip(new Uint8Array([]))).toBe(false);
  });
});
