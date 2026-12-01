// ReplayPlayer: topology on top, one goodput line below, a playhead that
// runs in real time (or faster) and can be scrubbed. Optional fix overlay.

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ReplayBundle, Frame } from '../types/replay';
import { TopologyCanvas } from './TopologyCanvas';
import { GoodputChart, valueAt } from './GoodputChart';
import { Toggle } from './Toggle';
import { fmtPct, fmtNum } from '../lib/format';

export interface ReplayPlayerProps {
  bundle: ReplayBundle;
  overlay?: ReplayBundle | null;
  overlayLabel?: string;
  overlayNote?: string;
  // Color of the overlay note: green for an accepted fix, red when VERIFY
  // rejected it.
  overlayTone?: 'green' | 'red';
  // Start with the fix overlay shown (for links that open it directly).
  overlayOn?: boolean;
  autoplay?: boolean;
  topoHeight?: number;
  speeds?: number[];
  title?: React.ReactNode;
  compact?: boolean;
}

export function ReplayPlayer({
  bundle,
  overlay,
  overlayLabel = 'fix run',
  overlayNote,
  overlayTone = 'green',
  overlayOn = false,
  autoplay = true,
  topoHeight = 380,
  speeds = [1, 4],
  title,
  compact,
}: ReplayPlayerProps) {
  const duration = bundle.goodput.length ? bundle.goodput[bundle.goodput.length - 1][0] + 1 : bundle.frames.length;
  const [t, setT] = useState(0);
  const [playing, setPlaying] = useState(autoplay);
  const [speed, setSpeed] = useState(speeds[speeds.length - 1]);
  const [bands, setBands] = useState(true);
  const [showFix, setShowFix] = useState(overlayOn);
  const tRef = useRef(0);
  tRef.current = t;

  useEffect(() => {
    setT(0);
  }, [bundle.run_id]);

  useEffect(() => {
    if (!playing) return;
    let raf = 0;
    let last = performance.now();
    const step = (now: number) => {
      const dt = (now - last) / 1000;
      last = now;
      let nt = tRef.current + dt * speed;
      if (nt >= duration) nt = 0;
      setT(nt);
      raf = requestAnimationFrame(step);
    };
    raf = requestAnimationFrame(step);
    return () => cancelAnimationFrame(raf);
  }, [playing, speed, duration]);

  const onKey = useCallback(
    (e: React.KeyboardEvent) => {
      if (e.key === ' ') {
        e.preventDefault();
        setPlaying((p) => !p);
      } else if (e.key === 'ArrowRight') {
        setPlaying(false);
        setT((x) => Math.min(duration - 0.001, Math.floor(x) + 1));
      } else if (e.key === 'ArrowLeft') {
        setPlaying(false);
        setT((x) => Math.max(0, Math.ceil(x) - 1));
      }
    },
    [duration],
  );

  const frame: Frame | null = bundle.frames[Math.min(bundle.frames.length - 1, Math.floor(t))] ?? null;
  const g = valueAt(bundle.goodput, t);
  const genEdge = useMemo(() => bundle.topology.edges.find((e) => e.from === 'gen'), [bundle]);
  const ge = frame && genEdge ? frame.edges[`${genEdge.from}->${genEdge.to}`] : undefined;
  const note = bundle.events.find((e) => e.kind === 'load_note')?.label;

  return (
    <div className="stage" tabIndex={0} onKeyDown={onKey}>
      <div className="stage-overlay">
        <div>{title}</div>
        <div className="stage-readout num">
          <span>
            goodput<b>{g == null ? 'n/a' : fmtPct(g)}</b>
          </span>
          <span>
            offered<b>{ge?.flow != null ? `${fmtNum(ge.flow)} rps` : 'n/a'}</b>
          </span>
          {!compact && (
            <span>
              p50<b>{ge?.latency_ms != null ? `${fmtNum(ge.latency_ms)} ms` : 'n/a'}</b>
            </span>
          )}
        </div>
      </div>
      <TopologyCanvas topology={bundle.topology} frame={frame} height={topoHeight} />
      <div className="chart-wrap">
        <GoodputChart
          series={bundle.goodput as [number, number][]}
          overlay={showFix && overlay ? (overlay.goodput as [number, number][]) : null}
          overlayLabel={overlayLabel}
          events={bundle.events}
          showBands={bands}
          duration={duration}
          time={t}
          onScrub={(nt) => {
            setPlaying(false);
            setT(nt);
          }}
          height={compact ? 120 : 160}
        />
      </div>
      <div className="player-bar">
        <button type="button" className="play-btn" aria-label={playing ? 'pause' : 'play'} onClick={() => setPlaying((p) => !p)}>
          {playing ? (
            <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden>
              <rect x="2" y="1.5" width="3.5" height="11" rx="1" fill="currentColor" />
              <rect x="8.5" y="1.5" width="3.5" height="11" rx="1" fill="currentColor" />
            </svg>
          ) : (
            <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden>
              <path d="M3.5 1.8v10.4c0 .5.6.8 1 .5l8-5.2a.6.6 0 000-1l-8-5.2c-.4-.3-1 0-1 .5z" fill="currentColor" />
            </svg>
          )}
        </button>
        <span className="time num">
          {t.toFixed(1)} s of {Math.round(duration)} s
        </span>
        {speeds.length > 1 && (
          <div className="seg" role="group" aria-label="speed">
            {speeds.map((s) => (
              <button key={s} type="button" className={s === speed ? 'on' : ''} onClick={() => setSpeed(s)}>
                {s}x
              </button>
            ))}
          </div>
        )}
        <span className="grow" />
        <Toggle on={bands} onChange={setBands} label="Trigger bands" />
        {overlay !== undefined && (
          <Toggle on={showFix && !!overlay} onChange={setShowFix} label="Fix overlay" disabled={!overlay} />
        )}
      </div>
      {(note || (showFix && overlayNote)) && (
        <div className="load-note">
          {note && <div>Measured: {note}.</div>}
          {showFix && overlayNote && <div style={{ color: overlayTone === 'red' ? 'var(--accent-ink)' : 'var(--body)' }}>Fix overlay ({overlayLabel}): {overlayNote}.</div>}
        </div>
      )}
    </div>
  );
}
