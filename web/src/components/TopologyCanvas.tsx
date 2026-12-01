// TopologyCanvas draws the fleet as it runs: nodes as cards, edges as
// curves, and requests as particles. Everything visual is driven by the
// current replay frame:
//   - particle spawn rate follows edge.flow (requests per second),
//   - particle speed slows with edge.latency_ms,
//   - the share of red particles follows edge.err_pct,
//   - a node in state "saturated" glows red, "down" or "hang" greys out.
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
  text: string;
  text2: string;
  text3: string;
  line: string;
  lineStrong: string;
  surface: string;
  surface2: string;
  red: string;
  redGlow: string;
  flow: string;
  green: string;
}

function readColors(el: Element): Colors {
  const cs = getComputedStyle(el);
  const v = (n: string, d: string) => cs.getPropertyValue(n).trim() || d;
  return {
    text: v('--text', '#f4f4f5'),
    text2: v('--text-2', '#c2c2c9'),
    text3: v('--text-3', '#93939d'),
    line: v('--line', '#26262c'),
    lineStrong: v('--line-strong', '#34343c'),
    surface: v('--surface', '#131317'),
    surface2: v('--surface-2', '#1a1a1f'),
    red: v('--red', '#ff4b4b'),
    redGlow: v('--red-glow', 'rgba(255,75,75,.5)'),
    flow: v('--flow', 'rgba(236,238,245,.9)'),
    green: v('--green', '#3ddc97'),
  };
}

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
        ctx.strokeStyle = err > 0.5 ? colors.red : colors.lineStrong;
        ctx.globalAlpha = err > 0.5 ? 0.35 + 0.25 * err : 1;
        ctx.lineWidth = 1.5;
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
        ctx.arc(x, y, pt.bad ? 2.4 : 2, 0, Math.PI * 2);
        ctx.fillStyle = pt.bad ? colors.red : colors.flow;
        ctx.globalAlpha = 0.25 + 0.75 * Math.sin(Math.PI * Math.min(1, pt.p * 1.05));
        ctx.fill();
      }
      particles.length = wi;
      ctx.globalAlpha = 1;

      // Offered-load label on generator edges (measured rps for this second).
      // Inner edges carry the end-to-end rate, so they are not labelled.
      ctx.font = '500 11px -apple-system, BlinkMacSystemFont, system-ui, sans-serif';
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
        const ly = vertical() ? my : my - 22;
        roundRect(lx - tw / 2 - 7, ly - 9, tw + 14, 18, 9);
        ctx.fillStyle = colors.surface2;
        ctx.globalAlpha = 0.92;
        ctx.fill();
        ctx.globalAlpha = 1;
        ctx.fillStyle = colors.text2;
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
        ctx.save();
        if (g > 0.02) {
          const pulse = 0.75 + 0.25 * Math.sin(now / 260);
          ctx.shadowColor = colors.redGlow;
          ctx.shadowBlur = 28 * g * pulse;
        }
        roundRect(x, y, cw, cardH, 11);
        ctx.fillStyle = colors.surface;
        ctx.globalAlpha = dead ? 0.45 : 1;
        ctx.fill();
        ctx.restore();
        roundRect(x, y, cw, cardH, 11);
        ctx.lineWidth = g > 0.05 ? 1.5 : 1;
        ctx.strokeStyle = g > 0.05 ? colors.red : colors.lineStrong;
        ctx.globalAlpha = dead ? 0.5 : g > 0.05 ? 0.4 + 0.6 * g : 1;
        if (dead) ctx.setLineDash([4, 4]);
        ctx.stroke();
        ctx.setLineDash([]);
        ctx.globalAlpha = dead ? 0.45 : 1;
        ctx.fillStyle = colors.text;
        ctx.font = '600 13px -apple-system, BlinkMacSystemFont, system-ui, sans-serif';
        ctx.textAlign = 'left';
        ctx.textBaseline = 'alphabetic';
        const label = n.role === 'generator' ? 'rl-load' : n.id;
        const sub = dead ? (st === 'restart' ? 'restarting' : st === 'down' ? 'down' : 'paused') : g > 0.05 ? 'saturated' : roleLabel[n.role] ?? n.role;
        const compactCard = cardH < 40;
        const numbered = cw < 80;
        if (numbered) {
          const num = /(\d+)$/.exec(n.id)?.[1] ?? label.slice(0, 2);
          ctx.font = '600 12px -apple-system, BlinkMacSystemFont, system-ui, sans-serif';
          ctx.textAlign = 'center';
          ctx.textBaseline = 'middle';
          ctx.fillText(num, x + cw / 2 - 3, y + cardH / 2 + 0.5);
          ctx.textAlign = 'left';
          ctx.textBaseline = 'alphabetic';
        } else if (compactCard) {
          ctx.font = '600 12px -apple-system, BlinkMacSystemFont, system-ui, sans-serif';
          ctx.textBaseline = 'middle';
          ctx.fillText(clip(ctx, label, cw - 30), x + 10, y + cardH / 2 + 0.5);
          const lw = ctx.measureText(label).width;
          ctx.fillStyle = g > 0.05 ? colors.red : colors.text3;
          ctx.font = '500 10.5px -apple-system, BlinkMacSystemFont, system-ui, sans-serif';
          ctx.textAlign = 'right';
          if (lw + ctx.measureText(sub).width + 40 <= cw) ctx.fillText(sub, x + cw - 20, y + cardH / 2 + 0.5);
          ctx.textAlign = 'left';
          ctx.textBaseline = 'alphabetic';
        } else {
          ctx.fillText(clip(ctx, label, cw - 28), x + 12, y + 19);
          ctx.fillStyle = g > 0.05 ? colors.red : colors.text3;
          ctx.font = '500 11px -apple-system, BlinkMacSystemFont, system-ui, sans-serif';
          ctx.fillText(sub, x + 12, y + 34);
        }
        // status dot
        ctx.beginPath();
        ctx.arc(x + cw - (numbered ? 7 : 11), compactCard || numbered ? y + cardH / 2 : y + 15, numbered ? 3 : 3.5, 0, Math.PI * 2);
        ctx.fillStyle = dead ? colors.text3 : g > 0.05 ? colors.red : colors.green;
        ctx.fill();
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
