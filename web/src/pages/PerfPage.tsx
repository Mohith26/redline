// Performance harness for Section 17.3: renders the topology from a
// shipped replay bundle while holding exactly N particles alive, and
// measures frame intervals with requestAnimationFrame for a fixed window.
// Results land in window.__redlinePerf for automated reading.

import { useEffect, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { TopologyCanvas } from '../components/TopologyCanvas';
import { readBundleFromURL } from '../lib/gzip';
import { checkBundle } from '../lib/bundle';
import type { ReplayBundle } from '../types/replay';
import { asset } from '../lib/env';

export interface PerfResult {
  particles: number;
  seconds: number;
  frames: number;
  fps_mean: number;
  frame_ms_p50: number;
  frame_ms_p95: number;
  frame_ms_p99: number;
  frame_ms_max: number;
  dropped_over_20ms: number;
  bundle: string;
  user_agent: string;
  viewport: string;
  dpr: number;
}

export function PerfPage() {
  const [params] = useSearchParams();
  const n = Number(params.get('particles') ?? 200);
  const secs = Number(params.get('seconds') ?? 6);
  const src = params.get('src') ?? '/bundles/index.json';
  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [bundleName, setBundleName] = useState('');
  const [res, setRes] = useState<PerfResult | null>(null);
  const [live, setLive] = useState<number>(0);
  const countRef = useRef(0);

  useEffect(() => {
    (async () => {
      let url = src;
      if (src.endsWith('index.json')) {
        const j = await (await fetch(asset(src))).json();
        url = `/bundles/${j.samples[0].file}`;
      }
      setBundleName(url);
      setBundle(checkBundle(await readBundleFromURL(asset(url))));
    })().catch(() => setBundle(null));
  }, [src]);

  useEffect(() => {
    if (!bundle) return;
    const times: number[] = [];
    let raf = 0;
    let t0 = 0;
    const warm = performance.now() + 1000;
    const step = (now: number) => {
      if (now >= warm) {
        if (!t0) t0 = now;
        times.push(now);
      }
      if (t0 && now - t0 >= secs * 1000) {
        const d = times.slice(1).map((t, i) => t - times[i]).sort((a, b) => a - b);
        const q = (p: number) => d[Math.min(d.length - 1, Math.floor(p * d.length))];
        const r: PerfResult = {
          particles: countRef.current,
          seconds: (times[times.length - 1] - times[0]) / 1000,
          frames: d.length,
          fps_mean: d.length / ((times[times.length - 1] - times[0]) / 1000),
          frame_ms_p50: q(0.5),
          frame_ms_p95: q(0.95),
          frame_ms_p99: q(0.99),
          frame_ms_max: d[d.length - 1],
          dropped_over_20ms: d.filter((x) => x > 20).length,
          bundle: bundleName,
          user_agent: navigator.userAgent,
          viewport: `${window.innerWidth}x${window.innerHeight}`,
          dpr: window.devicePixelRatio,
        };
        (window as unknown as { __redlinePerf: PerfResult }).__redlinePerf = r;
        setRes(r);
        return;
      }
      raf = requestAnimationFrame(step);
    };
    raf = requestAnimationFrame(step);
    return () => cancelAnimationFrame(raf);
  }, [bundle, secs, bundleName]);

  const frame = bundle ? bundle.frames[Math.floor(bundle.frames.length / 2)] : null;
  return (
    <div className="page wide">
      <h1 className="h-section">Topology performance: {n} particles</h1>
      <p className="muted small">Bundle {bundleName || 'loading'}. Measures requestAnimationFrame intervals for {secs} s after a 1 s warmup.</p>
      <div className="stage" style={{ marginTop: 12 }}>
        <TopologyCanvas topology={bundle?.topology ?? null} frame={frame} height={520} particleTarget={n} onFps={(f, p) => { setLive(f); countRef.current = p; }} />
      </div>
      <pre className="code-block code" style={{ padding: 14 }} data-testid="perf-result">{res ? JSON.stringify(res, null, 2) : `measuring... ${live.toFixed(1)} fps`}</pre>
    </div>
  );
}
