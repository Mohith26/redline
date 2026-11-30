// Scrubber is the playback control shared by the Finding replay panel
// and the full-page Replay mode. It owns the "play / pause / seek /
// reset" buttons and a time slider; it does *not* own the actual
// animation loop (the parent runs rAF against its own state). This
// split lets the Finding page sync the scrubber with its topology + goodput
// without the Scrubber needing to know about either.

export interface ScrubberProps {
  // Current frame index (float; floor applied by parent).
  frameIdx: number;
  frameCount: number;
  // Current playback time in seconds (just used for the "t = ..." label).
  t: number;
  playing: boolean;
  onPlayToggle: () => void;
  onSeek: (idx: number) => void;
  onReset?: () => void;
  // Optional playback speed selector (0.5x, 1x, 2x, 4x). If omitted,
  // the component hides the speed dropdown.
  speed?: number;
  onSpeedChange?: (speed: number) => void;
}

const SPEEDS = [0.5, 1, 2, 4];

export function Scrubber({
  frameIdx,
  frameCount,
  t,
  playing,
  onPlayToggle,
  onSeek,
  onReset,
  speed,
  onSpeedChange,
}: ScrubberProps) {
  const max = Math.max(0, frameCount - 1);
  const value = Math.max(0, Math.min(max, Math.floor(frameIdx)));
  return (
    <div className="replay-controls" role="group" aria-label="replay controls">
      <button type="button" onClick={onPlayToggle} aria-label={playing ? 'pause' : 'play'}>
        {playing ? 'pause' : 'play'}
      </button>
      {onReset && (
        <button type="button" onClick={onReset} aria-label="reset" title="reset to start">
          reset
        </button>
      )}
      <input
        type="range"
        min={0}
        max={max}
        step={1}
        value={value}
        onChange={(e) => onSeek(Number(e.target.value))}
        aria-label="frame"
      />
      {onSpeedChange && (
        <select
          value={speed ?? 1}
          onChange={(e) => onSpeedChange(Number(e.target.value))}
          aria-label="playback speed"
        >
          {SPEEDS.map((s) => (
            <option key={s} value={s}>
              {s}x
            </option>
          ))}
        </select>
      )}
      <span className="dim">t = {t.toFixed(1)}s</span>
      <span className="dim">frame {value + 1} / {frameCount}</span>
    </div>
  );
}
