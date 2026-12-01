import { describe, it, expect } from 'vitest';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { asset, STATIC } from './env';
import copy from '../content/landing.json';

describe('env', () => {
  it('is the server build under vitest and prefixes assets with the base', () => {
    expect(STATIC).toBe(false);
    expect(asset('/bundles/index.json')).toBe('/bundles/index.json');
    expect(asset('bundles/x.json.gz')).toBe('/bundles/x.json.gz');
    expect(asset('https://example.com/a')).toBe('https://example.com/a');
  });
});

describe('landing copy', () => {
  const idx = JSON.parse(readFileSync(resolve(__dirname, '../../public/bundles/index.json'), 'utf8')) as { samples: { pack: string }[] };
  it('has a card sentence for every recorded demo pack, and none for packs that are not shipped', () => {
    const packs = idx.samples.map((s) => s.pack).sort();
    expect(Object.keys(copy.cards).sort()).toEqual(packs);
  });
  it('has six how-it-works steps and keeps the accepted-fix caveat', () => {
    expect(copy.how).toHaveLength(6);
    expect(copy.notyet.join(' ')).toMatch(/removes a capacity cap/);
  });
});
