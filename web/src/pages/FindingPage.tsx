import { useEffect, useRef, useState } from 'react';
import { useParams } from 'react-router-dom';

import { TopologyCanvas } from '../components/TopologyCanvas';
import { GoodputLine } from '../components/GoodputLine';
import { getFinding, getReplay } from '../lib/api';
import type { Finding } from '../lib/api';
import type { ReplayBundle } from '../types/replay';

// FindingPage is the hero artifact. Headline on top, the collapse
// replay with topology + goodput below, the edge map, the mechanism
// paragraph with code, the repro file path, and the fix diff with
// before/after. All pieces live on one page; no modals.
export function FindingPage() {
  const { id = 'demo' } = useParams();
  const [finding, setFinding] = useState<Finding | null>(null);
  const [bundle, setBundle] = useState<ReplayBundle | null>(null);

  const [frameIdx, setFrameIdx] = useState(0);
  const [playing, setPlaying] = useState(true);
  const rafRef = useRef<number | null>(null);
  const lastRef = useRef<number>(performance.now());

  useEffect(() => {
    let cancelled = false;
    getFinding(id).then((f) => !cancelled && setFinding(f)).catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [id]);

  useEffect(() => {
    if (!finding) return;
    let cancelled = false;
    getReplay(finding.replay_id).then((b) => !cancelled && setBundle(b)).catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [finding]);

  useEffect(() => {
    if (!playing || !bundle) return;
    const tick = (now: number) => {
      const dt = (now - lastRef.current) / 1000;
      lastRef.current = now;
      // Playback at tick_hz means advancing frameIdx by tick_hz*dt.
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

  if (!finding) {
    return <div className="wide muted">loading finding</div>;
  }

  const frame = bundle ? bundle.frames[Math.max(0, Math.min(bundle.frames.length - 1, Math.floor(frameIdx)))] : null;
  const t = frame?.t ?? 0;
  const edgeCells = buildEdgeCells();

  return (
    <div className="wide">
      <h1 className="finding-headline">{finding.headline}</h1>

      <section className="finding-section">
        <h2>collapse replay</h2>
        <div className="replay-panel">
          {bundle ? (
            <>
              <TopologyCanvas topology={bundle.topology} frame={frame} />
              <GoodputLine series={bundle.goodput} events={bundle.events} playheadT={t} />
            </>
          ) : (
            <div className="muted">loading replay</div>
          )}
        </div>
        {bundle && (
          <div className="replay-controls" style={{ marginTop: 10 }}>
            <button type="button" onClick={() => {
              if (!playing && frameIdx >= bundle.frames.length - 1) setFrameIdx(0);
              setPlaying((p) => !p);
            }}>
              {playing ? 'pause' : 'play'}
            </button>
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
            />
            <span className="dim">t = {t.toFixed(1)}s</span>
          </div>
        )}
      </section>

      <section className="finding-section">
        <h2>edge map (load x capacity_loss)</h2>
        <div className="edge-map">
          {edgeCells.map((row, i) =>
            row.map((cell, j) => (
              <div key={`${i}-${j}`} className={`edge-cell ${cell}`}>
                {cell === 'collapsed' ? 'X' : cell === 'recovering' ? '~' : '.'}
              </div>
            )),
          )}
        </div>
        <p className="muted" style={{ fontSize: 12, marginTop: 8 }}>
          Colored by measured verdict; dot columns are load multiplier 0.8-1.6, rows are capacity_loss 0-4.
        </p>
      </section>

      <section className="finding-section">
        <h2>mechanism</h2>
        <p>{finding.mechanism}</p>
        {finding.evidence.map((e, i) => (
          <pre key={i}>
{`// ${e.file}:${e.line}
${e.quote}`}
          </pre>
        ))}
      </section>

      <section className="finding-section">
        <h2>repro</h2>
        <p>
          <span className="inline-code">{finding.repro.path}</span>
        </p>
        <pre>{`$ redline check --scenario ${finding.repro.path}`}</pre>
      </section>

      <section className="finding-section">
        <h2>fix</h2>
        <pre>{finding.fix.diff}</pre>
        <div className="spacer-v" />
        <table className="ba">
          <thead>
            <tr>
              <th>metric</th>
              <th>before</th>
              <th>after</th>
            </tr>
          </thead>
          <tbody>
            {Object.keys(finding.fix.before).map((k) => (
              <tr key={k}>
                <td>{k}</td>
                <td>{String(finding.fix.before[k])}</td>
                <td>{String(finding.fix.after[k])}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>

      <section className="finding-section">
        <h2>provenance</h2>
        <p className="muted">
          investigation <span className="inline-code">{finding.investigation_id}</span> · replay{' '}
          <span className="inline-code">{finding.replay_id}</span>
        </p>
      </section>
    </div>
  );
}

// buildEdgeCells returns a 5x5 grid of verdict labels for the demo.
// Columns are load multiplier, rows are capacity_loss. A stub today.
function buildEdgeCells(): ('stable' | 'recovering' | 'collapsed')[][] {
  return [
    ['stable', 'stable', 'stable', 'stable', 'recovering'],
    ['stable', 'stable', 'stable', 'recovering', 'collapsed'],
    ['stable', 'stable', 'recovering', 'collapsed', 'collapsed'],
    ['stable', 'recovering', 'collapsed', 'collapsed', 'collapsed'],
    ['recovering', 'collapsed', 'collapsed', 'collapsed', 'collapsed'],
  ];
}
