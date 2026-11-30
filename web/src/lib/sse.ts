// SSE helpers. The browser's native EventSource covers the live view;
// this module wraps it so the hook consumers can subscribe to a set of
// named events and unsubscribe cleanly on unmount.
//
// Why wrap? Two reasons:
//   1. EventSource silently reconnects on network blips and we don't
//      want duplicate handlers piling up. Centralising addEventListener
//      calls here means we can detach every one in close().
//   2. Tests and the Replay mode can swap in a fake stream (e.g. a
//      static ReplayBundle) by passing an object matching LiveStream.

import type { Frame, Topology } from '../types/replay';
import type { Hypothesis } from './api';

export interface PhaseEvent {
  name: string;
  elapsed_s: number;
  runs_used: number;
  tokens: number;
  dollars: number;
}

export interface LiveHandlers {
  topology?: (t: Topology) => void;
  frame?: (f: Frame) => void;
  phase?: (p: PhaseEvent) => void;
  hypotheses?: (h: Hypothesis[]) => void;
  done?: (payload: unknown) => void;
  error?: (err: Event | Error) => void;
}

export interface LiveStream {
  close: () => void;
}

// subscribeLive opens the SSE stream for the given URL and dispatches
// each event to the matching handler. It swallows JSON parse errors so
// a single malformed event cannot kill the stream.
export function subscribeLive(url: string, handlers: LiveHandlers): LiveStream {
  const es = new EventSource(url);
  const safe = (name: string, fn?: (payload: any) => void) => {
    if (!fn) return;
    es.addEventListener(name, (e) => {
      try {
        const data = JSON.parse((e as MessageEvent).data);
        fn(data);
      } catch (err) {
        if (handlers.error) handlers.error(err as Error);
      }
    });
  };
  safe('topology', handlers.topology);
  safe('frame', handlers.frame);
  safe('phase', handlers.phase);
  safe('hypotheses', handlers.hypotheses);
  safe('done', handlers.done);
  es.onerror = (e) => {
    if (handlers.error) handlers.error(e);
  };
  return {
    close: () => es.close(),
  };
}

// A utility for tests: synthesise a LiveStream that calls the frame
// handler with a static set of frames at a given cadence. Not used by
// production code but keeps the LiveStream interface easy to fake.
export function fakeLiveStream(frames: Frame[], handlers: LiveHandlers, hz = 10): LiveStream {
  let i = 0;
  const period = Math.max(10, Math.floor(1000 / hz));
  const timer = setInterval(() => {
    if (i >= frames.length) {
      clearInterval(timer);
      handlers.done?.({});
      return;
    }
    handlers.frame?.(frames[i]);
    i++;
  }, period);
  return {
    close: () => clearInterval(timer),
  };
}
