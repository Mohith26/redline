import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

// Every number in a demo title or detail must be one of the sample's
// recorded values (written by internal/api/exportdemo from trial records).
describe('web/public/bundles/index.json', () => {
  const idx = JSON.parse(readFileSync(resolve(__dirname, '../../public/bundles/index.json'), 'utf8')) as {
    samples: { title: string; detail: string; values: Record<string, number> }[];
  };
  it('has samples', () => {
    expect(idx.samples.length).toBeGreaterThan(0);
  });
  it('uses only recorded numbers in copy', () => {
    for (const s of idx.samples) {
      const vals = Object.values(s.values);
      for (const m of `${s.title} ${s.detail}`.matchAll(/\d+(?:\.\d+)?/g)) {
        expect(vals, `${m[0]} in "${s.title}"`).toContain(Number(m[0]));
      }
    }
  });
});
