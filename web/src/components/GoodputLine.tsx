import { useEffect, useRef } from 'react';
import type { ReplayEvent } from '../types/replay';

export interface GoodputLineProps {
  // [t, goodput] pairs; goodput is 0..1.
  series: [number, number][];
  events?: ReplayEvent[];
  // Playhead time in the same units as series[*][0].
  playheadT?: number | null;
  theme?: 'dark' | 'light';
}

// GoodputLine is a small custom line renderer. No charting library.
// It draws:
//  - shaded event bands (trigger_on..band_end_t)
//  - the goodput line itself
//  - a thin playhead
export function GoodputLine({ series, events = [], playheadT, theme = 'dark' }: GoodputLineProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;
    const dpr = Math.max(1, window.devicePixelRatio || 1);
    const resize = () => {
      const r = canvas.getBoundingClientRect();
      canvas.width = Math.max(1, Math.floor(r.width * dpr));
      canvas.height = Math.max(1, Math.floor(r.height * dpr));
      draw();
    };
    const draw = () => {
      const w = canvas.width;
      const h = canvas.height;
      const c = colors(theme);
      ctx.fillStyle = c.bg;
      ctx.fillRect(0, 0, w, h);
      if (series.length < 2) return;
      const tMin = series[0][0];
      const tMax = series[series.length - 1][0];
      const tRange = Math.max(0.001, tMax - tMin);
      const padX = 8 * dpr, padY = 10 * dpr;

      // Axes (just a baseline + 100% line)
      ctx.strokeStyle = c.grid;
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(padX, h - padY);
      ctx.lineTo(w - padX, h - padY);
      ctx.moveTo(padX, padY);
      ctx.lineTo(w - padX, padY);
      ctx.stroke();

      // Event bands
      for (const ev of events) {
        if (ev.band_end_t == null) continue;
        const x0 = padX + ((ev.t - tMin) / tRange) * (w - 2 * padX);
        const x1 = padX + ((ev.band_end_t - tMin) / tRange) * (w - 2 * padX);
        ctx.fillStyle = c.band;
        ctx.fillRect(x0, padY, Math.max(1, x1 - x0), h - 2 * padY);
      }

      // Line
      ctx.strokeStyle = c.line;
      ctx.lineWidth = 1.5 * dpr;
      ctx.beginPath();
      for (let i = 0; i < series.length; i++) {
        const [t, g] = series[i];
        const x = padX + ((t - tMin) / tRange) * (w - 2 * padX);
        const y = padY + (1 - Math.max(0, Math.min(1, g))) * (h - 2 * padY);
        if (i === 0) ctx.moveTo(x, y);
        else ctx.lineTo(x, y);
      }
      ctx.stroke();

      // Playhead
      if (playheadT != null) {
        const x = padX + ((playheadT - tMin) / tRange) * (w - 2 * padX);
        ctx.strokeStyle = c.playhead;
        ctx.lineWidth = 1 * dpr;
        ctx.beginPath();
        ctx.moveTo(x, padY);
        ctx.lineTo(x, h - padY);
        ctx.stroke();
      }
    };
    resize();
    const ro = new ResizeObserver(resize);
    ro.observe(canvas);
    return () => ro.disconnect();
  }, [series, events, playheadT, theme]);

  return <canvas ref={canvasRef} data-testid="goodput-line" />;
}

function colors(theme: 'dark' | 'light') {
  if (theme === 'light') {
    return { bg: '#ffffff', grid: '#e1e5eb', line: '#c81e1e', band: 'rgba(200,30,30,0.1)', playhead: '#11141a' };
  }
  return { bg: '#141820', grid: '#262c37', line: '#ff4d4d', band: 'rgba(255,77,77,0.14)', playhead: '#e6e8eb' };
}
