// Investigation: the live view over SSE. Left: topology and the goodput
// line of the run currently streaming. Right: the Case Board. Top: the
// phase rail with recorded elapsed time and runs used of budget.

import { useEffect, useMemo, useRef, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { dataSource, openLive, openRecordedPack, type CaseCard, type FrameMsg, type Investigation, type PhaseSpan, type RunInfo } from '../lib/api';
import type { Topology, ReplayEvent } from '../types/replay';
import { PhaseRail } from '../components/PhaseRail';
import { TopologyCanvas } from '../components/TopologyCanvas';
import { GoodputChart } from '../components/GoodputChart';
import { CaseCardView } from '../components/CaseCard';
import { fmtDuration, fmtLoad, fmtNum, fmtPct, fmtTokens, goodputColor, humanClass, shortRun, verdictColor } from '../lib/format';

// Mirrors replay.InferWindows in Go.
export function windowsFor(rows: number): ReplayEvent[] {
  const s = rows > 0 && rows < 45 ? 0.4 : 1;
  const r = (x: number) => Math.round(x * s);
  return [
    { t: r(5), kind: 'baseline_window', band_end_t: r(20), label: 'baseline window' },
    { t: r(20), kind: 'trigger_on', band_end_t: r(40), label: 'trigger window' },
    { t: r(40), kind: 'trigger_off', band_end_t: r(60), label: 'recovery window' },
  ];
}

// eventsForRun returns the chart bands for a run: the trial's recorded
// protocol windows and lever-timed trigger band when the engine wrote a
// trial record, otherwise the inferred windows.
export function eventsForRun(r: RunInfo | undefined, rows: number): ReplayEvent[] {
  const t = r?.trial;
  if (!t?.protocol) return windowsFor(rows);
  const p = t.protocol;
  const ev: ReplayEvent[] = [{ t: p.WarmupEnd, kind: 'baseline_window', band_end_t: p.BaselineEnd, label: 'baseline window' }];
  if (t.trigger_band) {
    const b = t.trigger_band;
    ev.push({ t: b.on_s, kind: 'trigger_on', band_end_t: b.off_s, label: (b.levers ?? []).join(', ') || 'trigger on' });
    if (p.RecoveryEnd > b.off_s) ev.push({ t: b.off_s, kind: 'trigger_off', band_end_t: p.RecoveryEnd, label: 'trigger removed' });
  } else if (p.RecoveryEnd > p.VulnerableEnd) {
    ev.push({ t: p.VulnerableEnd, kind: 'control_window', band_end_t: p.RecoveryEnd, label: 'trigger off (control)' });
  }
  return ev;
}

export function InvestigationPage({ demo }: { demo?: boolean } = {}) {
  const { id = '' } = useParams();
  const src = useMemo(() => dataSource(demo ? id : undefined), [demo, id]);
  const [inv, setInv] = useState<Investigation | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [mode, setMode] = useState<{ mode: 'live' | 'recorded'; speed?: number } | null>(null);
  const [topo, setTopo] = useState<Topology | null>(null);
  const [cards, setCards] = useState<CaseCard[]>([]);
  const [phases, setPhases] = useState<PhaseSpan[]>([]);
  const [runs, setRuns] = useState<RunInfo[]>([]);
  const [frames, setFrames] = useState<Record<string, FrameMsg[]>>({});
  const [streamRun, setStreamRun] = useState<string | null>(null);
  const [pinned, setPinned] = useState<string | null>(null);
  const [clock, setClock] = useState(0);
  const [done, setDone] = useState(false);
  const [streamErr, setStreamErr] = useState<string | null>(null);
  const createdRef = useRef<number>(0);

  useEffect(() => {
    setErr(null);
    src
      .investigation(id)
      .then((r) => {
        setInv(r.investigation);
        createdRef.current = r.investigation.created_at ? Date.parse(r.investigation.created_at) : 0;
      })
      .catch((e) => setErr((e as Error).message));
  }, [id, src]);

  useEffect(() => {
    if (!inv) return;
    setPhases([]);
    setRuns([]);
    setFrames({});
    setDone(false);
    const open = demo ? openRecordedPack : openLive;
    const close = open(
      id,
      {
        mode: setMode,
        topology: setTopo,
        cards: setCards,
        phase: (p) => {
          setClock((c) => Math.max(c, p.t));
          setPhases((prev) => {
            const next = prev.slice();
            let s = next.find((x) => x.name === p.name);
            if (!s) {
              s = { name: p.name, start: '', start_s: 0 };
              next.push(s);
            }
            if (p.kind === 'start') {
              s.start = p.at;
              s.start_s = p.t;
            } else {
              s.end = p.at;
              s.end_s = p.t;
            }
            return next.map((x) => ({ ...x }));
          });
        },
        run: (r) => {
          setRuns((prev) => (prev.some((x) => x.id === r.id) ? prev.map((x) => (x.id === r.id ? r : x)) : [...prev, r]));
          setStreamRun(r.id);
        },
        frame: (f) => {
          setClock((c) => Math.max(c, f.t));
          setFrames((prev) => ({ ...prev, [f.run]: [...(prev[f.run] ?? []), f] }));
        },
        done: () => setDone(true),
        error: (m) => setStreamErr(m),
      },
      demo ? 24 : undefined,
    );
    return close;
  }, [id, inv?.id]); // eslint-disable-line react-hooks/exhaustive-deps

  // In live mode the clock also advances between events.
  useEffect(() => {
    if (mode?.mode !== 'live' || done || !createdRef.current) return;
    const iv = setInterval(() => setClock((c) => Math.max(c, (Date.now() - createdRef.current) / 1000)), 1000);
    return () => clearInterval(iv);
  }, [mode?.mode, done]);

  const shown = pinned ?? streamRun;
  // In a recorded replay a trial's verdict is shown once its rows have
  // played, as it would appear live.
  const verdictKnown = (r: RunInfo) => mode?.mode !== 'recorded' || (frames[r.id]?.length ?? 0) >= r.stats.rows;
  const fr = shown ? frames[shown] ?? [] : [];
  const last = fr[fr.length - 1];
  const runInfo = runs.find((r) => r.id === shown);
  // Recorded runs know their final length; a live run uses the length its
  // profile implies in the current engine (fast 24 s, standard 60 s).
  const recordedRows = mode?.mode === 'recorded' ? inv?.runs.find((r) => r.id === shown)?.stats.rows : undefined;
  const finalRows = recordedRows ?? (inv?.profile === 'standard' ? 60 : 24);
  const series = useMemo(() => fr.map((f) => [f.i, f.goodput] as [number, number]), [fr]);
  const tailOf = (rid: string) => {
    const f = frames[rid] ?? [];
    const t = f.slice(-10);
    return t.length ? t.reduce((a, b) => a + b.goodput, 0) / t.length : null;
  };

  if (err) {
    return (
      <div className="page">
        <div className="error-box" role="alert">{err}</div>
      </div>
    );
  }
  if (!inv) return <div className="page"><div className="empty">Loading investigation</div></div>;

  const budgetRuns = inv.budget?.runs ?? inv.ledger?.run_budget;
  // A recorded replay reveals each card's state as the replay reaches it:
  // hidden before SUSPECT, testing once its first trial plays, and its
  // recorded outcome once TEST has ended.
  const phaseStarted = (n: string) => phases.some((p) => p.name === n && p.start);
  const phaseEnded = (n: string) => phases.some((p) => p.name === n && p.end);
  const seenRuns = new Set(runs.map((r) => r.id));
  const shownCards: CaseCard[] =
    mode?.mode !== 'recorded' || done
      ? cards
      : !phaseStarted('SUSPECT')
        ? []
        : cards.map((c) => {
            if (phaseEnded('TEST')) return c;
            const started = c.runs.some((r) => seenRuns.has(r));
            return { ...c, state: started ? 'testing' : 'suspected', status: undefined, reason: undefined, signals: undefined };
          });
  const tot = inv.ledger?.llm_totals;
  const findingLink = demo ? `/demo/${inv.id}/finding` : `/finding/${inv.id}`;
  return (
    <div className="page wide">
      <div className="inv-head">
        <div>
          <div className="eyebrow">{inv.target_ref || inv.id}</div>
          <h1 className="h-headline" style={{ marginTop: 4 }}>{inv.target}</h1>
        </div>
        <div style={{ display: 'flex', gap: 10, alignItems: 'center', flexWrap: 'wrap' }}>
          {mode?.mode === 'live' && !done && <span className="chip red live"><span className="dot" />Live</span>}
          {mode?.mode === 'recorded' && (
            <span className="chip" title="Replaying the recorded event log and per-second rows of a finished investigation">
              <span className="dot" style={{ color: 'var(--blue)' }} />Recorded investigation, {mode.speed}x
            </span>
          )}
          {inv.finding_id && (done || demo) && <Link className="btn" to={findingLink}>Open finding</Link>}
        </div>
      </div>

      <PhaseRail phases={phases} now={clock} />
      <div className="rail-meta" style={{ marginTop: 12 }}>
        <span>elapsed <b className="num">{fmtDuration(clock)}</b></span>
        <span>runs <b className="num">{runs.length}{budgetRuns ? ` of ${budgetRuns}` : ''}</b></span>
        {tot ? (
          <>
            <span>tokens <b className="num">{fmtTokens(tot.total_tokens)}</b>{tot.calls ? <span className="faint"> in {tot.calls} calls</span> : null}</span>
            <span>model wall <b className="num">{fmtDuration(tot.wall_ms / 1000)}</b></span>
            <span>LLM spend <b className="num">${tot.usd.toFixed(2)}</b></span>
          </>
        ) : (
          <>
            <span>tokens <b>not recorded</b></span>
            <span>LLM spend <b>not recorded</b>{inv.budget?.llm_usd != null && <span className="faint"> (budget ${inv.budget.llm_usd})</span>}</span>
          </>
        )}
        {inv.ledger?.method && <span>method <b>{inv.ledger.method}</b></span>}
        {inv.profile && <span>profile <b>{inv.profile}</b></span>}
      </div>
      {streamErr && !done && <div className="error-box" style={{ marginTop: 12 }}>{streamErr}</div>}

      <div className="inv-grid">
        <div className="stage">
          <div className="stage-overlay">
            <div className="small muted">
              {shown ? (
                <>
                  <b style={{ color: 'var(--text)' }}>{shortRun(shown, runInfo?.started_at)}</b>
                  {runInfo?.phase && <> in {runInfo.phase.toLowerCase()}</>}
                  {runInfo?.load_x != null && <>, {fmtLoad(runInfo.load_x)} of baseline</>}
                  {runInfo?.trial?.verdict && verdictKnown(runInfo) && <>, judge: <b style={{ color: verdictColor(runInfo.trial.verdict) }}>{humanClass(runInfo.trial.verdict)}</b></>}
                  {runInfo?.trial?.infra_invalid && <>, infra OOM (invalid)</>}
                </>
              ) : (
                'Waiting for the first run'
              )}
            </div>
            <div className="stage-readout num">
              <span>goodput<b>{last ? fmtPct(last.goodput) : 'n/a'}</b></span>
              <span>offered<b>{last ? `${fmtNum(last.offered_rps)} rps` : 'n/a'}</b></span>
              {(!last || Number.isFinite(last.p99_ms)) && <span>p99<b>{last ? `${fmtNum(last.p99_ms)} ms` : 'n/a'}</b></span>}
            </div>
          </div>
          <TopologyCanvas topology={topo} frame={last?.frame ?? null} height={320} />
          <div className="chart-wrap">
            <GoodputChart series={series} events={eventsForRun(runInfo?.trial ? runInfo : inv.runs.find((r) => r.id === shown) ?? runInfo, finalRows)} duration={Math.max(finalRows, fr.length)} time={last ? last.i : null} height={140} />
          </div>
          <div className="runs-strip" aria-label="runs">
            {runs.map((r) => {
              const tail = tailOf(r.id);
              return (
                <button
                  key={r.id}
                  type="button"
                  className={`run-pip ${r.id === shown ? 'on' : ''}`}
                  onClick={() => setPinned(r.id === pinned ? null : r.id)}
                  title={`${shortRun(r.id, r.started_at)}${r.phase ? `, ${r.phase.toLowerCase()}` : ''}${r.trial?.verdict ? `, ${humanClass(r.trial.verdict)}` : ''}${r.load_x != null ? `, ${fmtLoad(r.load_x)}` : ''}`}
                >
                  <span className="sw" style={{ background: r.trial?.infra_invalid ? 'var(--text-3)' : r.trial?.verdict && verdictKnown(r) ? verdictColor(r.trial.verdict) : tail == null ? 'var(--text-3)' : goodputColor(tail) }} />
                  <span className="num" style={r.trial?.infra_invalid ? { textDecoration: 'line-through' } : undefined}>
                    {r.trial ? `${r.trial.n} ${r.trial.kind.replace(/_/g, ' ')}` : r.load_x != null ? fmtLoad(r.load_x) : shortRun(r.id).replace(/ at .*/, '')}
                  </span>
                </button>
              );
            })}
            {pinned && (
              <button type="button" className="run-pip" onClick={() => setPinned(null)}>
                Follow live
              </button>
            )}
          </div>
        </div>
        <aside className="board">
          <div className="board-head">
            <h2 className="h-section">Case Board</h2>
            <span className="faint small">{cards.length} {cards.length === 1 ? 'hypothesis' : 'hypotheses'}</span>
          </div>
          {shownCards.length === 0 && <div className="case empty">No hypotheses recorded yet.</div>}
          {shownCards.map((c) => (
            <CaseCardView
              key={c.id}
              card={c}
              maxEvidence={1}
              onRun={(r) => setPinned(r)}
              runsMeta={Object.fromEntries(runs.map((r) => [r.id, r.started_at]))}
            />
          ))}
        </aside>
      </div>
    </div>
  );
}
