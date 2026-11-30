import { useEffect, useRef } from 'react';
import type { Frame, Topology } from '../types/replay';
import { edgeKey } from '../types/replay';

export interface TopologyCanvasProps {
  topology: Topology;
  frame?: Frame | null;
  // Total particles distributed across edges; tuned to the spec's 200
  // ceiling at 60 fps.
  particleCount?: number;
  theme?: 'dark' | 'light';
}

interface Particle {
  edgeIdx: number;
  u: number;   // 0..1 position along edge
  speed: number;
}

// TopologyCanvas draws the topology on a canvas 2D context with
// animated particles flowing along each edge. Node fill reflects the
// per-frame state (up/saturated/hang/down); edge width reflects flow.
// All state is kept in refs so we do not re-render on every rAF tick.
export function TopologyCanvas({
  topology,
  frame,
  particleCount = 200,
  theme = 'dark',
}: TopologyCanvasProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const frameRef = useRef<Frame | null | undefined>(frame);
  const topoRef = useRef<Topology>(topology);
  const particlesRef = useRef<Particle[]>([]);
  const rafRef = useRef<number | null>(null);
  const themeRef = useRef<'dark' | 'light'>(theme);

  // Keep refs in sync without triggering re-renders.
  useEffect(() => {
    frameRef.current = frame;
  }, [frame]);
  useEffect(() => {
    topoRef.current = topology;
    // Rebuild particles when topology changes.
    particlesRef.current = seedParticles(topology, particleCount);
  }, [topology, particleCount]);
  useEffect(() => {
    themeRef.current = theme;
  }, [theme]);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    particlesRef.current = seedParticles(topology, particleCount);

    const ctx = canvas.getContext('2d');
    if (!ctx) return;

    const dpr = Math.max(1, window.devicePixelRatio || 1);
    const resize = () => {
      const r = canvas.getBoundingClientRect();
      canvas.width = Math.max(1, Math.floor(r.width * dpr));
      canvas.height = Math.max(1, Math.floor(r.height * dpr));
    };
    resize();
    const ro = new ResizeObserver(resize);
    ro.observe(canvas);

    let last = performance.now();
    const loop = (now: number) => {
      const dt = Math.min(64, now - last) / 1000; // clamp big tab-switch gaps
      last = now;
      draw(ctx, canvas, topoRef.current, frameRef.current, particlesRef.current, dt, themeRef.current);
      rafRef.current = requestAnimationFrame(loop);
    };
    rafRef.current = requestAnimationFrame(loop);
    return () => {
      ro.disconnect();
      if (rafRef.current !== null) cancelAnimationFrame(rafRef.current);
    };
  }, [topology, particleCount]);

  return <canvas ref={canvasRef} data-testid="topology-canvas" />;
}

function seedParticles(topo: Topology, count: number): Particle[] {
  const n = Math.max(1, topo.edges.length);
  const perEdge = Math.max(1, Math.floor(count / n));
  const out: Particle[] = [];
  for (let i = 0; i < topo.edges.length; i++) {
    for (let k = 0; k < perEdge; k++) {
      out.push({
        edgeIdx: i,
        u: Math.random(),
        speed: 0.12 + Math.random() * 0.12, // u per second
      });
    }
  }
  return out;
}

function themeColors(theme: 'dark' | 'light') {
  if (theme === 'light') {
    return {
      edge: '#c7cdd5',
      node: '#ffffff',
      nodeStroke: '#11141a',
      label: '#11141a',
      particle: '#c81e1e',
      saturated: '#f0a400',
      hang: '#8a95a5',
      down: '#5b6572',
      restart: '#60a5fa',
      bg: '#fafbfc',
    };
  }
  return {
    edge: '#2a303c',
    node: '#1a1f28',
    nodeStroke: '#e6e8eb',
    label: '#e6e8eb',
    particle: '#ff4d4d',
    saturated: '#fbbf24',
    hang: '#8a95a5',
    down: '#5b6572',
    restart: '#60a5fa',
    bg: '#0b0d10',
  };
}

function nodePositions(topo: Topology, w: number, h: number): Map<string, [number, number]> {
  const pos = new Map<string, [number, number]>();
  // Use explicit x,y if provided (normalised 0..1); otherwise
  // lay out in a horizontal flow with role-based lanes.
  const roleLane: Record<string, number> = { generator: 0, lb: 1, replica: 2, entry: 2, dependency: 3 };
  const laneCounts = new Map<number, number>();
  const laneIdx = new Map<string, number>();
  for (const n of topo.nodes) {
    if (n.x == null || n.y == null) {
      const lane = roleLane[n.role] ?? 2;
      const c = laneCounts.get(lane) ?? 0;
      laneIdx.set(n.id, c);
      laneCounts.set(lane, c + 1);
    }
  }
  const padX = 48, padY = 48;
  for (const n of topo.nodes) {
    if (n.x != null && n.y != null) {
      pos.set(n.id, [padX + n.x * (w - 2 * padX), padY + n.y * (h - 2 * padY)]);
      continue;
    }
    const lane = roleLane[n.role] ?? 2;
    const laneTotal = Math.max(1, laneCounts.get(lane) ?? 1);
    const idx = laneIdx.get(n.id) ?? 0;
    const x = padX + ((lane + 0.5) / 4) * (w - 2 * padX);
    const y = padY + ((idx + 0.5) / laneTotal) * (h - 2 * padY);
    pos.set(n.id, [x, y]);
  }
  return pos;
}

function draw(
  ctx: CanvasRenderingContext2D,
  canvas: HTMLCanvasElement,
  topo: Topology,
  frame: Frame | null | undefined,
  particles: Particle[],
  dt: number,
  theme: 'dark' | 'light',
) {
  const w = canvas.width;
  const h = canvas.height;
  const c = themeColors(theme);

  ctx.fillStyle = c.bg;
  ctx.fillRect(0, 0, w, h);

  const pos = nodePositions(topo, w, h);

  // Draw edges first (under nodes), with width based on flow if we have a frame.
  for (const e of topo.edges) {
    const a = pos.get(e.from);
    const b = pos.get(e.to);
    if (!a || !b) continue;
    const flow = frame?.edges?.[edgeKey(e.from, e.to)]?.flow ?? 0.7;
    ctx.strokeStyle = c.edge;
    ctx.lineWidth = Math.max(1, 1 + flow * 2);
    ctx.beginPath();
    ctx.moveTo(a[0], a[1]);
    ctx.lineTo(b[0], b[1]);
    ctx.stroke();
  }

  // Advance and draw particles.
  for (const p of particles) {
    const e = topo.edges[p.edgeIdx];
    if (!e) continue;
    const a = pos.get(e.from);
    const b = pos.get(e.to);
    if (!a || !b) continue;
    const flow = frame?.edges?.[edgeKey(e.from, e.to)]?.flow ?? 0.7;
    // Particle speed proportional to flow; when flow drops, particles
    // slow and bunch, which is the saturation visual the spec wants.
    const v = p.speed * (0.3 + flow * 1.0);
    p.u += v * dt;
    while (p.u > 1) p.u -= 1;
    const x = a[0] + (b[0] - a[0]) * p.u;
    const y = a[1] + (b[1] - a[1]) * p.u;
    ctx.fillStyle = c.particle;
    ctx.globalAlpha = 0.85;
    ctx.beginPath();
    ctx.arc(x, y, 2.2, 0, Math.PI * 2);
    ctx.fill();
    ctx.globalAlpha = 1;
  }

  // Draw nodes.
  for (const n of topo.nodes) {
    const p = pos.get(n.id);
    if (!p) continue;
    const s = frame?.nodes?.[n.id];
    const state = s?.state ?? 'up';
    const cpu = s?.cpu ?? 0;
    const r = 18;
    // Saturation glow
    if (state === 'saturated') {
      ctx.fillStyle = c.saturated;
      ctx.globalAlpha = 0.25 + Math.min(0.5, cpu * 0.4);
      ctx.beginPath();
      ctx.arc(p[0], p[1], r + 10, 0, Math.PI * 2);
      ctx.fill();
      ctx.globalAlpha = 1;
    }
    // Body
    let fill = c.node;
    if (state === 'hang') fill = c.hang;
    else if (state === 'down') fill = c.down;
    else if (state === 'restart') fill = c.restart;
    ctx.fillStyle = fill;
    ctx.strokeStyle = c.nodeStroke;
    ctx.lineWidth = 1.5;
    ctx.beginPath();
    ctx.arc(p[0], p[1], r, 0, Math.PI * 2);
    ctx.fill();
    ctx.stroke();

    // Role mark
    ctx.fillStyle = c.label;
    ctx.font = '600 11px Inter, system-ui, sans-serif';
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    ctx.fillText(roleGlyph(n.role), p[0], p[1]);

    // Label
    ctx.font = '500 11px Inter, system-ui, sans-serif';
    ctx.fillText(n.service, p[0], p[1] + r + 12);
  }
}

function roleGlyph(role: string): string {
  switch (role) {
    case 'generator': return 'G';
    case 'lb': return 'L';
    case 'replica': return 'R';
    case 'entry': return 'E';
    case 'dependency': return 'D';
    default: return '?';
  }
}
