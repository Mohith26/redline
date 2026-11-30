import { useEffect, useRef, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';

import { TopologyCanvas } from '../components/TopologyCanvas';
import { GoodputLine } from '../components/GoodputLine';
import { getReplay, loadReplayFromURL } from '../lib/api';
import type { ReplayBundle } from '../types/replay';

// ReplayModePage loads a replay bundle and plays it back. If a "src"
// query param points at a static JSON file it loads from there (the
// "no backend required" mode); otherwise it hits /api/replay/{id}.
export function ReplayModePage() {
  const { id = 'demo' } = useParams();
  const [params] = useSearchParams();
  const src = params.get('src');

  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [frameIdx, setFrameIdx] = useState(0);
  const [playing, setPlaying] = useState(true);
  const rafRef = useRef<number | null>(null);
  const lastRef = useRef<number>(performance.now());

  useEffect(() => {
    let cancelled = false;
    const promise = src ? loadReplayFromURL(src) : getReplay(id);
    promise.then((b) => !cancelled && setBundle(b)).catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [id, src]);

  useEffect(() => {
    if (!playing || !bundle) return;
    const tick = (now: number) => {
      const dt = (now - lastRef.current) / 1000;
      lastRef.current = now;
      setFrameIdx((prev) => {
        const next = prev + bundle.tick_hz * dt;
        if (next >= bundle.frames.length - 1) {
          setPlaying(false);
          return bundle.frames.length - 1;
        }
        return next;
      });
      rafRef.current = requestAnimationFrame(tick);
    };
    lastRef.current = performance.now();
    rafRef.current = requestAnimationFrame(tick);
    return () => {
      if (rafRef.current != null) cancelAnimationFrame(rafRef.current);
    };
  }, [playing, bundle]);

  if (!bundle) return <div className="wide muted">loading replay</div>;

  const frame = bundle.frames[Math.max(0, Math.min(bundle.frames.length - 1, Math.floor(frameIdx)))];
  const t = frame?.t ?? 0;

  return (
    <div className="replay-fullscreen">
      <div className="title-bar">
        <strong>recorded investigation</strong>
        <span className="muted">run {bundle.run_id} · {bundle.frames.length} frames · {bundle.tick_hz} Hz</span>
      </div>
      <TopologyCanvas topology={bundle.topology} frame={frame} />
      <div className="controls-bar">
        <button type="button" onClick={() => {
          if (!playing && frameIdx >= bundle.frames.length - 1) setFrameIdx(0);
          setPlaying((p) => !p);
        }}>
          {playing ? 'pause' : 'play'}
        </button>
        <div style={{ flex: 1, height: 60 }}>
          <GoodputLine series={bundle.goodput} events={bundle.events} playheadT={t} />
        </div>
        <input
          type="range"
          min={0}
          max={bundle.frames.length - 1}
          step={1}
          value={Math.floor(frameIdx)}
          onChange={(e) => {
            setPlaying(false);
            setFrameIdx(Number(e.target.value));
          }}
          style={{ flex: 1 }}
        />
        <span className="dim">t = {t.toFixed(1)}s</span>
      </div>
    </div>
  );
}
