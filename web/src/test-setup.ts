import '@testing-library/jest-dom/vitest';

// jsdom has no ResizeObserver; the canvas components call it on mount.
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
(globalThis as unknown as { ResizeObserver: typeof ResizeObserverStub }).ResizeObserver =
  (globalThis as unknown as { ResizeObserver?: typeof ResizeObserverStub }).ResizeObserver ?? ResizeObserverStub;

// jsdom's HTMLCanvasElement.getContext returns null; stub a tiny shim
// with just the methods the components call so renders do not crash.
if (typeof HTMLCanvasElement !== 'undefined') {
  const proto = HTMLCanvasElement.prototype as unknown as {
    getContext: (type: string) => unknown;
  };
  proto.getContext = () => ({
    canvas: { width: 100, height: 100 } as unknown as HTMLCanvasElement,
    clearRect: () => {},
    fillRect: () => {},
    strokeRect: () => {},
    beginPath: () => {},
    closePath: () => {},
    moveTo: () => {},
    lineTo: () => {},
    quadraticCurveTo: () => {},
    measureText: (t: string) => ({ width: t.length * 7 }),
    stroke: () => {},
    fill: () => {},
    arc: () => {},
    fillText: () => {},
    save: () => {},
    restore: () => {},
    translate: () => {},
    scale: () => {},
    setTransform: () => {},
    setLineDash: () => {},
    getLineDash: () => [],
    set fillStyle(_: string) {},
    set strokeStyle(_: string) {},
    set lineWidth(_: number) {},
    set globalAlpha(_: number) {},
    set font(_: string) {},
    set shadowColor(_: string) {},
    set shadowBlur(_: number) {},
    set textAlign(_: string) {},
    set textBaseline(_: string) {},
  });
}

if (typeof window !== 'undefined' && !(window as unknown as { requestAnimationFrame?: unknown }).requestAnimationFrame) {
  (window as unknown as { requestAnimationFrame: (cb: FrameRequestCallback) => number }).requestAnimationFrame = (cb) => setTimeout(() => cb(performance.now()), 16) as unknown as number;
  (window as unknown as { cancelAnimationFrame: (id: number) => void }).cancelAnimationFrame = (id) => clearTimeout(id);
}
