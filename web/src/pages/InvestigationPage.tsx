import { useEffect, useRef, useState } from 'react';
import { Link, useParams } from 'react-router-dom';

import { TopologyCanvas } from '../components/TopologyCanvas';
import { GoodputLine } from '../components/GoodputLine';
import type { Frame, Topology, ReplayEvent } from '../types/replay';
import { getReplay } from '../lib/api';

// InvestigationPage shows the live view. For now the "live" SSE
// stream is the demo bundle paced at 10 Hz by the Go server. The
// page subscribes to /api/live/{id} and renders topology + goodput
// as frames arrive. The case board is still fixture data.

const PHASES = ['Map', 'Suspect', 'Test', 'Trace', 'Fix', 'Verify'] as const;

export function InvestigationPage() {
  const { id = 'demo' } = useParams();
  const [topology, setTopology] = useState<Topology | null>(null);
  const [frame, setFrame] = useState<Frame | null>(null);
  const [goodput, setGoodput] = useState<[number, number][]>([]);
  const [events, setEvents] = useState<ReplayEvent[]>([]);
  const esRef = useRef<EventSource | null>(null);

  // Fetch the full bundle up front so the goodput line has its span,
  // then subscribe to the SSE live stream for the moving playhead.
  useEffect(() => {
    let cancelled = false;
    getReplay(id)
      .then((b) => {
        if (cancelled) return;
        setTopology(b.topology);
        setGoodput(b.goodput);
        setEvents(b.events);
      })
      .catch(() => {});
    const es = new EventSource(`/api/live/${id}`);
    esRef.current = es;
    es.addEventListener('topology', (e) => {
      try {
        setTopology(JSON.parse((e as MessageEvent).data) as Topology);
      } catch { /* ignore */ }
    });
    es.addEventListener('frame', (e) => {
      try {
        setFrame(JSON.parse((e as MessageEvent).data) as Frame);
      } catch { /* ignore */ }
    });
    es.addEventListener('done', () => {
      es.close();
    });
    es.onerror = () => {
      // Server closes after done; ignore so we do not spam reconnects.
    };
    return () => {
      cancelled = true;
      es.close();
    };
  }, [id]);

  const t = frame?.t ?? 0;
  const activePhase = pickPhase(t);

  return (
    <div className="wide">
      <div className="phase-rail">
        <div className="phases">
          {PHASES.map((p, i) => (
            <span
              key={p}
              className={`phase ${activePhase === i ? 'active' : activePhase > i ? 'done' : ''}`}
            >
              {p}
            </span>
          ))}
        </div>
        <div className="budget">
          <span>elapsed <strong>{Math.round(t)}s</strong></span>
          <span>runs <strong>12 / 30</strong></span>
          <span>tokens <strong>18.4k</strong></span>
          <span>$ <strong>0.00</strong></span>
        </div>
      </div>

      <div className="investigation-grid">
        <section className="canvas-wrap">
          <h3>topology</h3>
          <div className="canvas-stack">
            {topology ? (
              <TopologyCanvas topology={topology} frame={frame} />
            ) : (
              <div className="muted">loading topology</div>
            )}
            <GoodputLine series={goodput} events={events} playheadT={t} />
          </div>
        </section>
        <aside className="board-wrap">
          <h3>case board</h3>
          <div className="cards">
            <HypothesisCard
              klass="lock"
              title="Lock and core scaling"
              claim="Package-level mutex taken on every request; throughput falls as cores rise."
              excerpt="gateway/session.go:88  sessionsMu.Lock()"
              state="confirmed"
              verdict="metastable"
              href={`/finding/demo`}
            />
            <HypothesisCard
              klass="retry"
              title="Retry amplification"
              claim="Client retries x3 with no backoff can amplify load during recovery."
              excerpt="gateway/client.go:21  retries=3, backoff=none"
              state="testing"
            />
            <HypothesisCard
              klass="pool"
              title="Pool exhaustion"
              claim="Connection pool size 4 with 30 s acquire timeout."
              excerpt="mailbox/db.go:14  maxOpen=4"
              state="suspected"
            />
          </div>
        </aside>
      </div>
    </div>
  );
}

function pickPhase(t: number): number {
  // Toy mapping: tie the phase rail to the demo bundle's timeline
  // so the UI animates through the phases over 30 seconds.
  if (t < 3) return 0;
  if (t < 8) return 1;
  if (t < 18) return 2;
  if (t < 24) return 3;
  if (t < 28) return 4;
  return 5;
}

function HypothesisCard(props: {
  klass: string;
  title: string;
  claim: string;
  excerpt: string;
  state: 'suspected' | 'testing' | 'confirmed' | 'refuted';
  verdict?: string;
  href?: string;
}) {
  const body = (
    <>
      <div className="title">
        <span className="class-icon" aria-hidden>
          {props.klass[0].toUpperCase()}
        </span>
        {props.title}
      </div>
      <div className="claim">{props.claim}</div>
      <div className="excerpt">{props.excerpt}</div>
      <div className="chips-row">
        <span className={`chip-small state-${props.state}`}>{props.state}</span>
        {props.verdict && (
          <span className={`chip-small verdict-${props.verdict}`}>{props.verdict}</span>
        )}
      </div>
    </>
  );
  if (props.href) {
    return (
      <Link to={props.href} className="card" style={{ color: 'inherit', border: undefined }}>
        {body}
      </Link>
    );
  }
  return <div className="card">{body}</div>;
}
