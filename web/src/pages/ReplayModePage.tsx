// ReplayModePage is "no-backend" replay. If a bundle id is in the URL
// we try the API first; if the API 404s or the route is /replay without
// an id, we show a drop zone that accepts .json / .json.gz bundles and
// renders them client-side. Gzip is handled with the native
// DecompressionStream so the page has zero npm dependencies.
//
// When the id is "demo" or any id the server knows, the API path works
// and we also keep the drop zone visible (minimised) so users can swap
// in a different bundle without reloading.

import { useEffect, useRef, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';

import { TopologyCanvas } from '../components/TopologyCanvas';
import { GoodputLine } from '../components/GoodputLine';
import { DropZone } from '../components/DropZone';
import { Scrubber } from '../components/Scrubber';
import { EventTimeline } from '../components/EventTimeline';
import { NodeInspector } from '../components/NodeInspector';
import { getReplay } from '../lib/api';
import { readBundleFromURL } from '../lib/gzip';
import type { ReplayBundle } from '../types/replay';

export function ReplayModePage() {
  const { id } = useParams();
  const [params] = useSearchParams();
  const src = params.get('src');

  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [frameIdx, setFrameIdx] = useState(0);
  const [playing, setPlaying] = useState(true);
  const [speed, setSpeed] = useState(1);
  const [selectedNode, setSelectedNode] = useState<string | null>(null);
  const rafRef = useRef<number | null>(null);
  const lastRef = useRef<number>(performance.now());

  useEffect(() => {
    let cancelled = false;
    async function load() {
      try {
        let b: ReplayBundle | null = null;
        if (src) {
          b = await readBundleFromURL<ReplayBundle>(src);
        } else if (id) {
          b = await getReplay(id);
        }
        if (!cancelled && b) setBundle(b);
      } catch (e) {
        if (!cancelled) setErr((e as Error).message);
      }
    }
    void load();
    return () => { cancelled = true; };
  }, [id, src]);

  useEffect(() => {
    if (!playing || !bundle) return;
    const tick = (now: number) => {
      const dt = (now - lastRef.current) / 1000;
      lastRef.current = now;
      setFrameIdx((prev) => {
        const next = prev + bundle.tick_hz * dt * speed;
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
  }, [playing, bundle, speed]);

  if (!bundle) {
    return (
      <div className="replay-empty">
        <div className="title-bar">
          <strong>replay mode</strong>
          <span className="muted">no backend required</span>
        </div>
        <div className="replay-empty-body">
          <DropZone onLoad={(b) => { setFrameIdx(0); setPlaying(true); setBundle(b); }} />
          {err && <div className="dropzone-error">{err}</div>}
          <div className="muted" style={{ marginTop: 20, fontSize: 12, maxWidth: 480, textAlign: 'center' }}>
            Drop a <code>.json</code> or <code>.json.gz</code> bundle. The page reads it with
            <code> DecompressionStream</code>, validates the version, and renders the topology
            + goodput line.
          </div>
        </div>
      </div>
    );
  }

  const frame = bundle.frames[Math.max(0, Math.min(bundle.frames.length - 1, Math.floor(frameIdx)))];
  const t = frame?.t ?? 0;

  return (
    <div className="replay-fullscreen">
      <div className="title-bar">
        <div>
          <strong>recorded investigation</strong>
          <span className="muted" style={{ marginLeft: 12 }}>
            run {bundle.run_id} &middot; {bundle.frames.length} frames &middot; {bundle.tick_hz} Hz
          </span>
        </div>
        <button
          type="button"
          className="button"
          onClick={() => { setBundle(null); setFrameIdx(0); setPlaying(true); }}
        >
          load another
        </button>
      </div>
      <div className="replay-body">
        <TopologyCanvas
          topology={bundle.topology}
          frame={frame}
          onNodeClick={(id) => setSelectedNode(id)}
          selectedNode={selectedNode}
        />
        <aside className="replay-side">
          <EventTimeline
            events={bundle.events}
            currentT={t}
            onPick={(pt) => {
              const idx = nearestFrameIndex(bundle.frames.map((f) => f.t), pt);
              setPlaying(false);
              setFrameIdx(idx);
            }}
          />
          {selectedNode && (
            <NodeInspector
              topology={bundle.topology}
              frame={frame}
              nodeID={selectedNode}
              onClose={() => setSelectedNode(null)}
            />
          )}
        </aside>
      </div>
      <div className="controls-bar">
        <div style={{ flex: 1, height: 60 }}>
          <GoodputLine series={bundle.goodput} events={bundle.events} playheadT={t} />
        </div>
        <Scrubber
          frameIdx={frameIdx}
          frameCount={bundle.frames.length}
          t={t}
          playing={playing}
          onPlayToggle={() => {
            if (!playing && frameIdx >= bundle.frames.length - 1) setFrameIdx(0);
            setPlaying((p) => !p);
          }}
          onSeek={(i) => { setPlaying(false); setFrameIdx(i); }}
          onReset={() => { setFrameIdx(0); setPlaying(true); }}
          speed={speed}
          onSpeedChange={setSpeed}
        />
      </div>
    </div>
  );
}

function nearestFrameIndex(ts: number[], target: number): number {
  let best = 0;
  let bestD = Infinity;
  for (let i = 0; i < ts.length; i++) {
    const d = Math.abs(ts[i] - target);
    if (d < bestD) { bestD = d; best = i; }
  }
  return best;
}
