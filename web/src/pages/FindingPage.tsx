// FindingPage is the hero artifact. Sections, in order:
//   1. headline   (one sentence)
//   2. collapse replay   (topology + goodput + scrubber + events)
//   3. edge map   (2D region plot with the finding's load/cap highlighted)
//   4. mechanism   (paragraph + code excerpts)
//   5. repro   (file path + example `redline` command)
//   6. fix   (diff viewer + before/after table)
//   7. provenance
//
// Each section lives in its own <section> so the article prints cleanly
// and the Table of Contents on the right can scroll-spy.

import { useEffect, useMemo, useRef, useState } from 'react';
import { Link, useParams } from 'react-router-dom';

import { TopologyCanvas } from '../components/TopologyCanvas';
import { GoodputLine } from '../components/GoodputLine';
import { EdgeMap, buildDemoCells } from '../components/EdgeMap';
import type { EdgeMapCell } from '../components/EdgeMap';
import { DiffViewer } from '../components/DiffViewer';
import { BeforeAfter } from '../components/BeforeAfter';
import { Scrubber } from '../components/Scrubber';
import { EventTimeline } from '../components/EventTimeline';
import { NodeInspector } from '../components/NodeInspector';
import { getFinding, getReplay, getRuns } from '../lib/api';
import type { Finding, RunEntry } from '../lib/api';
import type { ReplayBundle } from '../types/replay';

export function FindingPage() {
  const { id = 'demo' } = useParams();
  const [finding, setFinding] = useState<Finding | null>(null);
  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [runs, setRuns] = useState<RunEntry[]>([]);

  const [frameIdx, setFrameIdx] = useState(0);
  const [playing, setPlaying] = useState(true);
  const [speed, setSpeed] = useState(1);
  const [selectedNode, setSelectedNode] = useState<string | null>(null);
  const rafRef = useRef<number | null>(null);
  const lastRef = useRef<number>(performance.now());

  useEffect(() => {
    let cancelled = false;
    getFinding(id).then((f) => !cancelled && setFinding(f)).catch(() => {});
    return () => { cancelled = true; };
  }, [id]);

  useEffect(() => {
    if (!finding) return;
    let cancelled = false;
    getReplay(finding.replay_id).then((b) => !cancelled && setBundle(b)).catch(() => {});
    getRuns(finding.investigation_id)
      .then((r) => !cancelled && setRuns(r.runs))
      .catch(() => {});
    return () => { cancelled = true; };
  }, [finding]);

  useEffect(() => {
    if (!playing || !bundle) return;
    const tick = (now: number) => {
      const dt = (now - lastRef.current) / 1000;
      lastRef.current = now;
      // Playback at tick_hz means advancing frameIdx by tick_hz*dt*speed.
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

  const frame = useMemo(() => {
    if (!bundle) return null;
    const i = Math.max(0, Math.min(bundle.frames.length - 1, Math.floor(frameIdx)));
    return bundle.frames[i] ?? null;
  }, [bundle, frameIdx]);
  const t = frame?.t ?? 0;
  const edgeCells = useMemo<EdgeMapCell[]>(
    () => (finding ? buildDemoCells(finding) : []),
    [finding],
  );

  if (!finding) {
    return <div className="wide muted">loading finding</div>;
  }

  const highlight = {
    load: Number(finding.edge?.load ?? 1.4),
    capacity_loss: Number(finding.edge?.capacity_loss ?? 2),
  };

  return (
    <article className="wide finding-page">
      <nav className="finding-toc" aria-label="sections">
        <a href="#headline">headline</a>
        <a href="#replay">replay</a>
        <a href="#edgemap">edge map</a>
        <a href="#mechanism">mechanism</a>
        <a href="#repro">repro</a>
        <a href="#fix">fix</a>
        <a href="#provenance">provenance</a>
      </nav>

      <section id="headline" className="finding-section finding-hero">
        <h1 className="finding-headline">{finding.headline}</h1>
        <div className="finding-badges">
          <span className="chip-small class-tag">{finding.class}</span>
          {finding.fix?.accepted && <span className="chip-small verdict-stable">fix accepted</span>}
          <span className="chip-small">load {highlight.load.toFixed(1)}x</span>
          <span className="chip-small">-{highlight.capacity_loss} replicas</span>
          {finding.edge?.duration_s != null && (
            <span className="chip-small">{Number(finding.edge.duration_s).toFixed(0)}s fault</span>
          )}
          {finding.edge?.cpu_cores != null && (
            <span className="chip-small">{Number(finding.edge.cpu_cores).toFixed(0)} cores</span>
          )}
        </div>
      </section>

      <section id="replay" className="finding-section">
        <h2>collapse replay</h2>
        <div className="replay-panel">
          {bundle ? (
            <>
              <TopologyCanvas
                topology={bundle.topology}
                frame={frame}
                onNodeClick={(id) => setSelectedNode(id)}
                selectedNode={selectedNode}
              />
              <GoodputLine series={bundle.goodput} events={bundle.events} playheadT={t} />
            </>
          ) : (
            <div className="muted">loading replay</div>
          )}
        </div>
        {bundle && (
          <>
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
            <EventTimeline
              events={bundle.events}
              currentT={t}
              onPick={(pt) => {
                // Jump the scrubber to the frame index closest to pt.
                const idx = findFrameIndex(bundle.frames.map((f) => f.t), pt);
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
          </>
        )}
      </section>

      <section id="edgemap" className="finding-section">
        <h2>edge map (load x capacity_loss)</h2>
        <div className="edge-map-wrap">
          <EdgeMap cells={edgeCells} highlight={highlight} />
          <div className="edge-legend">
            <div><span className="edge-swatch v-stable" /> stable</div>
            <div><span className="edge-swatch v-recovering" /> recovering</div>
            <div><span className="edge-swatch v-collapsed" /> collapsed</div>
          </div>
        </div>
        <p className="muted" style={{ fontSize: 12, marginTop: 8 }}>
          Dots are measured verdicts; the crosshair marks the failure point reported in this finding.
        </p>
      </section>

      <section id="mechanism" className="finding-section">
        <h2>mechanism</h2>
        <p className="mechanism-text">{finding.mechanism}</p>
        {finding.evidence.map((e, i) => (
          <pre key={i} className="evidence-block">
{`// ${e.file}:${e.line}
${e.quote}`}
          </pre>
        ))}
      </section>

      <section id="repro" className="finding-section">
        <h2>repro</h2>
        <p>
          <span className="inline-code">{finding.repro.path}</span>
        </p>
        <pre>{`$ redline check --scenario ${finding.repro.path}`}</pre>
        <p className="muted" style={{ fontSize: 12 }}>
          This is a CI-ready gate: it reruns the exact lever pattern that triggered the collapse and
          compares the observed verdict against the recorded one. Any regression exits non-zero.
        </p>
      </section>

      <section id="fix" className="finding-section">
        <h2>fix</h2>
        <DiffViewer diff={finding.fix.diff} />
        <div className="spacer-v" />
        <BeforeAfter before={finding.fix.before} after={finding.fix.after} />
      </section>

      {runs.length > 0 && (
        <section className="finding-section" aria-label="runs">
          <h2>runs</h2>
          <ul className="runs-list">
            {runs.map((r) => (
              <li key={r.run_id}>
                <strong>{r.run_id}</strong>
                {r.profile && <span className="dim"> &middot; {r.profile}</span>}
                {r.verdict && <span className={`chip-small verdict-${r.verdict}`} style={{ marginLeft: 8 }}>{r.verdict}</span>}
                {r.goodput != null && <span className="dim" style={{ marginLeft: 8 }}>goodput {(r.goodput * 100).toFixed(0)}%</span>}
                {r.load != null && <span className="dim" style={{ marginLeft: 8 }}>load {r.load.toFixed(1)}x</span>}
              </li>
            ))}
          </ul>
        </section>
      )}

      <section id="provenance" className="finding-section">
        <h2>provenance</h2>
        <p className="muted">
          investigation{' '}
          <Link to={`/investigation/${finding.investigation_id}`} className="inline-code">
            {finding.investigation_id}
          </Link>{' '}
          &middot; replay{' '}
          <Link to={`/replay/${finding.replay_id}`} className="inline-code">
            {finding.replay_id}
          </Link>
        </p>
        <pre>{JSON.stringify(finding.provenance, null, 2)}</pre>
      </section>
    </article>
  );
}

// findFrameIndex returns the index of the frame whose t is closest to
// the target. Linear scan; frame counts in the demo stay in the low
// hundreds so a binary search would be overkill.
function findFrameIndex(ts: number[], target: number): number {
  let best = 0;
  let bestD = Infinity;
  for (let i = 0; i < ts.length; i++) {
    const d = Math.abs(ts[i] - target);
    if (d < bestD) { bestD = d; best = i; }
  }
  return best;
}
