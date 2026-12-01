// TopologyCanvas draws the fleet as it runs: nodes as cards, edges as
// curves, and requests as particles. Everything visual is driven by the
// current replay frame:
//   - particle spawn rate follows edge.flow (requests per second),
//   - particle speed slows with edge.latency_ms,
//   - the share of accent (failing) particles follows edge.err_pct,
//   - a node in state "saturated" gets an accent outline, "down" or
//     "hang" greys out.
// Canvas 2D, one rAF loop, no allocation in the hot path beyond the
// particle pool.

import { useEffect, useRef } from 'react';
import type { Frame, Topology, TopologyNode } from '../types/replay';

export interface TopologyCanvasProps {
  topology: Topology | null;
  frame: Frame | null;
  height?: number;
  /** Hold exactly this many particles alive (performance harness). */
  particleTarget?: number;
  /** Frames per second callback, measured from rAF timestamps every second. */
  onFps?: (fps: number, particles: number) => void;
}

interface Particle {
  e: number; // edge index
  p: number; // 0..1 along the curve
  v: number; // progress per second
  bad: boolean;
}

interface Colors {
  ink: string;
  body: string;
  meta: string;
  line: string;
  line2: string;
  panel: string;
  bg: string;
  accent: string;
  flow: string;
}

// Colors come from the site's design tokens: thin strokes in --line2,
// text in --ink and --meta, the accent only for failing requests and
// saturated nodes.
function readColors(el: Element): Colors {
  const cs = getComputedStyle(el);
  const v = (n: string, d: string) => cs.getPropertyValue(n).trim() || d;
  return {
    ink: v('--ink', '#f2f1ec'),
    body: v('--body', '#bfbdb5'),
    meta: v('--meta', '#8f8d86'),
    line: v('--line', '#252523'),
    line2: v('--line2', '#3b3a37'),
    panel: v('--panel', '#131312'),
    bg: v('--bg', '#0d0d0c'),
    accent: v('--accent', '#ff7043'),
    flow: v('--flow', 'rgba(242,241,236,.62)'),
  };
}

const FONT = "Geist, ui-sans-serif, system-ui, -apple-system, sans-serif";

const MAX_PARTICLES = 420;

const roleLabel: Record<string, string> = {
  generator: 'load generator',
  entry: 'entry',
  replica: 'replica',
  dependency: 'dependency',
  lb: 'load balancer',
};

export function TopologyCanvas({ topology, frame, height = 360, particleTarget, onFps }: TopologyCanvasProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const frameRef = useRef<Frame | null>(frame);
  const topoRef = useRef<Topology | null>(topology);
  const targetRef = useRef<number | undefined>(particleTarget);
  const fpsRef = useRef(onFps);
  frameRef.current = frame;
  topoRef.current = topology;
  targetRef.current = particleTarget;
  fpsRef.current = onFps;

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;
    let colors = readColors(document.documentElement);
    const mo = new MutationObserver(() => {
      colors = readColors(document.documentElement);
    });
    mo.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });

    let w = 0;
    let h = 0;
    const dpr = Math.min(window.devicePixelRatio || 1, 2);
    const resize = () => {
      const r = canvas.getBoundingClientRect();
      w = Math.max(1, r.width);
      h = Math.max(1, r.height);
      canvas.width = Math.round(w * dpr);
      canvas.height = Math.round(h * dpr);
    };
    resize();
    const ro = new ResizeObserver(resize);
    ro.observe(canvas);

    const particles: Particle[] = [];
    let spawnAcc: number[] = [];
    let glow = new Map<string, number>(); // eased saturation per node
    let last = performance.now();
    let fpsCount = 0;
    let fpsT0 = last;
    let raf = 0;

    // Narrow screens flow top to bottom instead of left to right.
    const vertical = () => w < 620;
    const nodePos = (n: TopologyNode, i: number, count: number) => {
      const along = n.x ?? (i + 1) / (count + 1);
      const across = n.y ?? 0.5;
      if (vertical()) {
        const padY = 96;
        return { x: 24 + across * (w - 48), y: padY + along * (h - padY - 40) };
      }
      const padX = Math.min(110, w * 0.11);
      const padY = crowd > 4 ? 30 : 56;
      return { x: padX + along * (w - 2 * padX), y: padY + across * (h - 2 * padY) };
    };

    const cardW = () => (vertical() ? Math.min(170, w * 0.46) : Math.max(96, Math.min(150, w * 0.12)));
    // Dense layers (a 6-replica fleet) get shorter single-line cards so
    // neighbours do not overlap.
    let crowd = 1;
    let cardH = 44;
    let byX = new Map<number, number>();
    // On a narrow (vertical) stage a layer of several replicas sits side by
    // side, so each card gets an equal share of the width; below about 80
    // px it becomes a numbered card (the replica's index, no subtitle).
    const nodeW = (n: TopologyNode) => {
      const k = byX.get(n.x ?? -1) ?? 1;
      if (!vertical() || k <= 2) return cardW();
      return Math.max(30, Math.min(cardW(), (w - 48) / (k + 1) - 4));
    };
    const fitCards = (topo: Topology) => {
      byX = new Map<number, number>();
      topo.nodes.forEach((n) => byX.set(n.x ?? -1, (byX.get(n.x ?? -1) ?? 0) + 1));
      crowd = Math.max(1, ...byX.values());
      const across = vertical() ? w - 48 : h - 2 * (crowd > 4 ? 30 : 56);
      const gap = across / (crowd + 1);
      cardH = vertical() ? 44 : Math.max(24, Math.min(44, gap - 4));
    };

    // Bezier from the trailing side of a to the leading side of b.
    const curve = (ax: number, ay: number, bx: number, by: number, t: number) => {
      const u = 1 - t;
      const bz = (p0: number, p1: number, p2: number, p3: number) => u * u * u * p0 + 3 * u * u * t * p1 + 3 * u * t * t * p2 + t * t * t * p3;
      if (vertical()) {
        const y0 = ay + cardH / 2;
        const y3 = by - cardH / 2;
        const dy = Math.max(16, (y3 - y0) * 0.5);
        return [bz(ax, ax, bx, bx), bz(y0, y0 + dy, y3 - dy, y3)] as const;
      }
      const x0 = ax + cardW() / 2;
      const x3 = bx - cardW() / 2;
      const dx = Math.max(40, (x3 - x0) * 0.5);
      return [bz(x0, x0 + dx, x3 - dx, x3), bz(ay, ay, by, by)] as const;
    };

    const roundRect = (x: number, y: number, ww: number, hh: number, r: number) => {
      ctx.beginPath();
      ctx.moveTo(x + r, y);
      ctx.lineTo(x + ww - r, y);
      ctx.quadraticCurveTo(x + ww, y, x + ww, y + r);
      ctx.lineTo(x + ww, y + hh - r);
      ctx.quadraticCurveTo(x + ww, y + hh, x + ww - r, y + hh);
      ctx.lineTo(x + r, y + hh);
      ctx.quadraticCurveTo(x, y + hh, x, y + hh - r);
      ctx.lineTo(x, y + r);
      ctx.quadraticCurveTo(x, y, x + r, y);
      ctx.closePath();
    };

    const draw = (now: number) => {
      raf = requestAnimationFrame(draw);
      const dt = Math.min(0.05, (now - last) / 1000);
      last = now;
      fpsCount++;
      if (now - fpsT0 >= 1000) {
        fpsRef.current?.((fpsCount * 1000) / (now - fpsT0), particles.length);
        fpsCount = 0;
        fpsT0 = now;
      }
      const topo = topoRef.current;
      const fr = frameRef.current;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      ctx.clearRect(0, 0, w, h);
      if (!topo || topo.nodes.length === 0) return;

      fitCards(topo);
      const pos = new Map<string, { x: number; y: number }>();
      topo.nodes.forEach((n, i) => pos.set(n.id, nodePos(n, i, topo.nodes.length)));
      if (spawnAcc.length !== topo.edges.length) spawnAcc = topo.edges.map(() => 0);

      // Normalise flow so the busiest edge spawns about 34 particles/s.
      let maxFlow = 0;
      topo.edges.forEach((e) => {
        const f = fr?.edges[`${e.from}->${e.to}`]?.flow ?? 0;
        if (f > maxFlow) maxFlow = f;
      });

      // Edges.
      topo.edges.forEach((e) => {
        const a = pos.get(e.from);
        const b = pos.get(e.to);
        if (!a || !b) return;
        const es = fr?.edges[`${e.from}->${e.to}`];
        const err = (es?.err_pct ?? 0) / 100;
        ctx.beginPath();
        for (let k = 0; k <= 24; k++) {
          const [x, y] = curve(a.x, a.y, b.x, b.y, k / 24);
          if (k === 0) ctx.moveTo(x, y);
          else ctx.lineTo(x, y);
        }
        ctx.strokeStyle = err > 0.5 ? colors.accent : colors.line2;
        ctx.globalAlpha = err > 0.5 ? 0.3 + 0.25 * err : 1;
        ctx.lineWidth = 1;
        ctx.stroke();
        ctx.globalAlpha = 1;
      });

      // Spawn.
      const target = targetRef.current;
      if (target !== undefined) {
        let k = 0;
        while (particles.length < Math.min(target, MAX_PARTICLES) && topo.edges.length > 0) {
          const ei = (particles.length + k++) % topo.edges.length;
          const es = fr?.edges[`${topo.edges[ei].from}->${topo.edges[ei].to}`];
          particles.push({ e: ei, p: Math.random(), v: speedFor(es?.latency_ms), bad: Math.random() < (es?.err_pct ?? 0) / 100 });
        }
        if (particles.length > target) particles.length = target;
      } else if (maxFlow > 0) {
        topo.edges.forEach((e, ei) => {
          const es = fr?.edges[`${e.from}->${e.to}`];
          const f = es?.flow ?? 0;
          if (f <= 0) return;
          spawnAcc[ei] += (f / maxFlow) * 34 * dt;
          while (spawnAcc[ei] >= 1) {
            spawnAcc[ei] -= 1;
            if (particles.length >= MAX_PARTICLES) break;
            particles.push({ e: ei, p: 0, v: speedFor(es?.latency_ms) * (0.9 + Math.random() * 0.2), bad: Math.random() < (es?.err_pct ?? 0) / 100 });
          }
        });
      }

      // Advance and draw particles.
      let wi = 0;
      for (let i = 0; i < particles.length; i++) {
        const pt = particles[i];
        pt.p += pt.v * dt;
        if (pt.p >= 1) {
          if (target !== undefined) {
            pt.p -= 1;
          } else {
            continue;
          }
        }
        particles[wi++] = pt;
        const e = topo.edges[pt.e];
        if (!e) continue;
        const a = pos.get(e.from);
        const b = pos.get(e.to);
        if (!a || !b) continue;
        const [x, y] = curve(a.x, a.y, b.x, b.y, pt.p);
        ctx.beginPath();
        ctx.arc(x, y, pt.bad ? 2.1 : 1.7, 0, Math.PI * 2);
        ctx.fillStyle = pt.bad ? colors.accent : colors.flow;
        ctx.globalAlpha = 0.25 + 0.75 * Math.sin(Math.PI * Math.min(1, pt.p * 1.05));
        ctx.fill();
      }
      particles.length = wi;
      ctx.globalAlpha = 1;

      // Offered-load label on generator edges (measured rps for this second).
      // Inner edges carry the end-to-end rate, so they are not labelled.
      ctx.font = `400 11px ${FONT}`;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      topo.edges.forEach((e) => {
        const a = pos.get(e.from);
        const b = pos.get(e.to);
        const f = fr?.edges[`${e.from}->${e.to}`]?.flow;
        if (!a || !b || f == null || e.from !== 'gen') return;
        const [mx, my] = curve(a.x, a.y, b.x, b.y, 0.5);
        const txt = `${Math.round(f)} rps offered`;
        const tw = ctx.measureText ? ctx.measureText(txt).width : 40;
        const lx = vertical() ? mx + tw / 2 + 16 : mx;
        const ly = vertical() ? my : my - 20;
        ctx.fillStyle = colors.meta;
        ctx.fillText(txt, lx, ly);
      });

      // Nodes.
      topo.nodes.forEach((n) => {
        const cw = nodeW(n);
        const p = pos.get(n.id)!;
        const st = fr?.nodes[n.id]?.state ?? 'up';
        const sat = st === 'saturated' ? 1 : 0;
        const g = (glow.get(n.id) ?? 0) + (sat - (glow.get(n.id) ?? 0)) * Math.min(1, dt * 4);
        glow.set(n.id, g);
        const dead = st === 'down' || st === 'hang' || st === 'restart';
        const x = p.x - cw / 2;
        const y = p.y - cardH / 2;
        roundRect(x, y, cw, cardH, 10);
        ctx.fillStyle = colors.panel;
        ctx.globalAlpha = dead ? 0.45 : 1;
        ctx.fill();
        ctx.lineWidth = 1;
        ctx.strokeStyle = g > 0.05 ? colors.accent : colors.line2;
        ctx.globalAlpha = dead ? 0.5 : g > 0.05 ? 0.45 + 0.55 * g : 1;
        if (dead) ctx.setLineDash([3, 3]);
        ctx.stroke();
        ctx.setLineDash([]);
        ctx.globalAlpha = dead ? 0.45 : 1;
        ctx.fillStyle = colors.ink;
        ctx.font = `500 13px ${FONT}`;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'alphabetic';
        const label = n.role === 'generator' ? 'rl-load' : n.id;
        const sub = dead ? (st === 'restart' ? 'restarting' : st === 'down' ? 'down' : 'paused') : g > 0.05 ? 'saturated' : roleLabel[n.role] ?? n.role;
        const compactCard = cardH < 40;
        const numbered = cw < 80;
        if (numbered) {
          const num = /(\d+)$/.exec(n.id)?.[1] ?? label.slice(0, 2);
          ctx.font = `500 12px ${FONT}`;
          ctx.textAlign = 'center';
          ctx.textBaseline = 'middle';
          ctx.fillText(num, x + cw / 2 - 3, y + cardH / 2 + 0.5);
          ctx.textAlign = 'left';
          ctx.textBaseline = 'alphabetic';
        } else if (compactCard) {
          ctx.font = `500 12px ${FONT}`;
          ctx.textBaseline = 'middle';
          ctx.fillText(clip(ctx, label, cw - 30), x + 10, y + cardH / 2 + 0.5);
          const lw = ctx.measureText(label).width;
          ctx.fillStyle = g > 0.05 ? colors.accent : colors.meta;
          ctx.font = `400 10.5px ${FONT}`;
          ctx.textAlign = 'right';
          if (lw + ctx.measureText(sub).width + 40 <= cw) ctx.fillText(sub, x + cw - 20, y + cardH / 2 + 0.5);
          ctx.textAlign = 'left';
          ctx.textBaseline = 'alphabetic';
        } else {
          ctx.fillText(clip(ctx, label, cw - 28), x + 12, y + 19);
          ctx.fillStyle = g > 0.05 ? colors.accent : colors.meta;
          ctx.font = `400 11px ${FONT}`;
          ctx.fillText(sub, x + 12, y + 34);
        }
        // status dot: only for a saturated (accent) or stopped (meta) node
        if (dead || g > 0.05) {
          ctx.beginPath();
          ctx.arc(x + cw - (numbered ? 7 : 11), compactCard || numbered ? y + cardH / 2 : y + 15, numbered ? 2.5 : 3, 0, Math.PI * 2);
          ctx.fillStyle = dead ? colors.meta : colors.accent;
          ctx.fill();
        }
        ctx.globalAlpha = 1;
      });
    };
    raf = requestAnimationFrame(draw);
    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
      mo.disconnect();
      glow = new Map();
    };
  }, []);

  return (
    <canvas
      ref={canvasRef}
      data-testid="topology-canvas"
      className="stage-canvas"
      style={{ height }}
      role="img"
      aria-label={topology ? `Topology with ${topology.nodes.length} nodes and ${topology.edges.length} edges` : 'Topology'}
    />
  );
}

function speedFor(latencyMs?: number): number {
  // Travel time grows with latency: about 0.9 s when fast, up to 3.2 s.
  const travel = 0.9 + Math.min(2.3, (latencyMs ?? 0) / 450);
  return 1 / travel;
}

function clip(ctx: CanvasRenderingContext2D, s: string, max: number): string {
  if (!ctx.measureText || ctx.measureText(s).width <= max) return s;
  let t = s;
  while (t.length > 1 && ctx.measureText(t + '...').width > max) t = t.slice(0, -1);
  return t + '...';
}
