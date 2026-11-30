// InvestigationPage is the live view. It composes:
//   - PhaseRail across the top
//   - TopologyCanvas (left-main) + GoodputLine stacked under it
//   - CaseBoard (right-aside)
//   - NodeInspector as a floating pane when a node is clicked
//
// Data arrives over SSE at /api/events?inv=<id>. Event handlers push
// into local state; refs are used only inside the canvas components.
//
// If the SSE stream is unavailable we still fetch the replay bundle so
// the goodput line + topology show something. The orchestrator for a
// freshly-created investigation isn't wired yet; it falls through to
// the demo bundle server-side. That matches the StartPage expectation.

import { useEffect, useMemo, useRef, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';

import { TopologyCanvas } from '../components/TopologyCanvas';
import { GoodputLine } from '../components/GoodputLine';
import { PhaseRail, PHASES } from '../components/PhaseRail';
import type { PhaseEvent } from '../lib/sse';
import { CaseBoard } from '../components/CaseBoard';
import { NodeInspector } from '../components/NodeInspector';
import { EventTimeline } from '../components/EventTimeline';
import { subscribeLive } from '../lib/sse';
import {
  buildEventsURL,
  getHypotheses,
  getInvestigation,
  getReplay,
} from '../lib/api';
import type { Hypothesis, InvestigationSummary } from '../lib/api';
import type { Frame, ReplayEvent, Topology } from '../types/replay';

export function InvestigationPage() {
  const { id = 'demo' } = useParams();
  const [search] = useSearchParams();
  const targetFromQuery = search.get('target');

  const [summary, setSummary] = useState<InvestigationSummary | null>(null);
  const [topology, setTopology] = useState<Topology | null>(null);
  const [frame, setFrame] = useState<Frame | null>(null);
  const [goodput, setGoodput] = useState<[number, number][]>([]);
  const [events, setEvents] = useState<ReplayEvent[]>([]);
  const [hypotheses, setHypotheses] = useState<Hypothesis[]>([]);
  const [phase, setPhase] = useState<PhaseEvent | null>(null);
  const [selectedNode, setSelectedNode] = useState<string | null>(null);
  const [streamState, setStreamState] = useState<'connecting' | 'live' | 'done' | 'error'>('connecting');
  const didFetchReplayRef = useRef(false);

  // Fetch summary so the title and budget cap are known.
  useEffect(() => {
    let cancelled = false;
    getInvestigation(id)
      .then((s) => !cancelled && setSummary(s))
      .catch(() => {});
    return () => { cancelled = true; };
  }, [id]);

  // Fetch the full replay bundle up front so the goodput line has its
  // span even before SSE frames arrive. Also pre-populates the topology.
  useEffect(() => {
    if (didFetchReplayRef.current) return;
    didFetchReplayRef.current = true;
    let cancelled = false;
    getReplay(id)
      .then((b) => {
        if (cancelled) return;
        setTopology(b.topology);
        setGoodput(b.goodput);
        setEvents(b.events);
      })
      .catch(() => {});
    getHypotheses(id)
      .then((hs) => !cancelled && setHypotheses(hs))
      .catch(() => {});
    return () => { cancelled = true; };
  }, [id]);

  // Subscribe to live events.
  useEffect(() => {
    setStreamState('connecting');
    const url = buildEventsURL(id);
    const stream = subscribeLive(url, {
      topology: (t) => {
        setTopology(t);
        setStreamState('live');
      },
      frame: (f) => {
        setFrame(f);
        setStreamState('live');
      },
      phase: (p) => setPhase(p),
      hypotheses: (h) => setHypotheses(h),
      done: () => setStreamState('done'),
      error: () => setStreamState('error'),
    });
    return () => stream.close();
  }, [id]);

  const t = frame?.t ?? 0;
  const activeIdx = phase ? PHASES.indexOf(phase.name as (typeof PHASES)[number]) : 0;
  const title = useMemo(() => {
    if (summary?.target?.ref) return summary.target.ref;
    if (targetFromQuery) return targetFromQuery;
    return 'investigation';
  }, [summary, targetFromQuery]);

  const budget = summary?.budget ?? { runs: 30, llm_tokens: 400000, llm_usd: 0 };

  return (
    <div className="wide investigation-page">
      <header className="investigation-head">
        <div>
          <div className="inv-target dim">target</div>
          <div className="inv-title">{title}</div>
        </div>
        <div className="inv-state">
          <span className={`stream-pill stream-${streamState}`}>{streamStateLabel(streamState)}</span>
          {summary?.state && <span className="chip-small">{summary.state}</span>}
          {activeIdx >= 0 && PHASES[activeIdx] && (
            <span className={`chip-small phase-tag phase-${PHASES[activeIdx].toLowerCase()}`}>{PHASES[activeIdx]}</span>
          )}
        </div>
      </header>

      <PhaseRail current={phase} budget={budget} />

      <div className="investigation-grid">
        <section className="canvas-wrap">
          <h3>topology</h3>
          <div className="canvas-stack">
            {topology ? (
              <TopologyCanvas
                topology={topology}
                frame={frame}
                onNodeClick={(id) => setSelectedNode(id)}
                selectedNode={selectedNode}
              />
            ) : (
              <div className="muted">loading topology</div>
            )}
            <GoodputLine series={goodput} events={events} playheadT={t} />
          </div>
          <EventTimeline events={events} currentT={t} onPick={() => { /* InvestigationPage does not scrub */ }} />
          {selectedNode && topology && (
            <NodeInspector
              topology={topology}
              frame={frame}
              nodeID={selectedNode}
              onClose={() => setSelectedNode(null)}
            />
          )}
        </section>
        <CaseBoard hypotheses={hypotheses} />
      </div>
    </div>
  );
}

function streamStateLabel(s: 'connecting' | 'live' | 'done' | 'error'): string {
  switch (s) {
    case 'connecting': return 'connecting';
    case 'live': return 'live';
    case 'done': return 'complete';
    case 'error': return 'offline';
  }
}
