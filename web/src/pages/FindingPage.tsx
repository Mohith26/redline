// Finding page (Section 4.3). Every number shown is read from the
// investigation's artifacts or computed from its measured runs.

import { useEffect, useMemo, useState } from 'react';
import { Link, useParams, useSearchParams } from 'react-router-dom';
import { api, type FindingView, type RunInfo } from '../lib/api';
import type { ReplayBundle } from '../types/replay';
import { ReplayPlayer } from '../components/ReplayPlayer';
import { EdgeMap } from '../components/EdgeMap';
import { RunScatter } from '../components/RunScatter';
import { CodeExcerpt } from '../components/CodeExcerpt';
import { DiffView } from '../components/DiffView';
import { fmtDate, fmtLoad, fmtNum, fmtPct, humanClass, shortRun } from '../lib/format';

export function FindingPage() {
  const { id = '' } = useParams();
  const [params, setParams] = useSearchParams();
  const [fv, setFv] = useState<FindingView | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [fixBundle, setFixBundle] = useState<ReplayBundle | null>(null);
  const runParam = params.get('run');

  useEffect(() => {
    api.finding(id).then(setFv).catch((e) => setErr((e as Error).message));
  }, [id]);

  const inv = fv?.investigation;
  const runId = runParam ?? inv?.key_run ?? null;

  useEffect(() => {
    if (!inv || !runId) return;
    api.replay(inv.id, runId).then(setBundle).catch((e) => setErr((e as Error).message));
  }, [inv?.id, runId]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!inv || !fv?.fix_run) return;
    api.replay(inv.id, fv.fix_run).then(setFixBundle).catch(() => setFixBundle(null));
  }, [inv?.id, fv?.fix_run]); // eslint-disable-line react-hooks/exhaustive-deps

  const selectRun = (r: string) => {
    setParams({ run: r }, { replace: false });
    document.getElementById('replay')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  };

  if (err) return <div className="page"><div className="error-box" role="alert">{err}</div></div>;
  if (!fv || !inv) return <div className="page"><div className="empty">Loading finding</div></div>;

  const f = fv.finding;
  const card = fv.cards[0];
  const confirmed = f.confirmed === true;
  const nConf = Array.isArray(f.confirmations) ? f.confirmations.length : 0;
  const selRun = inv.runs.find((r) => r.id === runId);
  const trace = fv.edge_trace as { min_load?: number; runs?: number; skipped?: boolean; reason?: string } | undefined;

  return (
    <div className="page">
      <header className="f-head">
        <div className="meta">
          <span className="chip">{inv.target}</span>
          {confirmed ? (
            <span className="chip red"><span className="dot" />Confirmed by the judge</span>
          ) : (
            <span className="chip amber"><span className="dot" />Not confirmed</span>
          )}
          {card?.class && <span className="chip">{humanClass(card.class)}</span>}
          <span className="faint small">{fmtDate(inv.created_at)}</span>
        </div>
        <h1 className="h-headline" data-testid="headline">
          {(fv.headline_parts ?? [{ text: f.headline }]).map((p, i) =>
            p.run ? (
              <a
                key={i}
                className="hl-num num"
                href={`?run=${p.run}`}
                title={`${shortRun(p.run)}${p.note ? `, ${p.note}` : ''}`}
                onClick={(e) => {
                  e.preventDefault();
                  selectRun(p.run!);
                }}
              >
                {p.text}
              </a>
            ) : (
              <span key={i}>{p.text}</span>
            ),
          )}
        </h1>
        <p className="status-note">
          {confirmed
            ? `The judge recorded ${nConf} confirming ${nConf === 1 ? 'experiment' : 'experiments'} for this hypothesis.`
            : `The engine's summary of the tested hypothesis; the judge recorded ${nConf} confirming experiments. Below is what was measured.`}
        </p>
      </header>

      <nav className="toc" aria-label="sections">
        <a href="#replay">Collapse replay</a>
        <a href="#edgemap">Edge map</a>
        <a href="#mechanism">Mechanism</a>
        <a href="#repro">Repro</a>
        <a href="#fix">Fix</a>
        <a href="#provenance">Provenance</a>
      </nav>

      <section className="f-section" id="replay" style={{ marginTop: 20 }}>
        <div className="sec-head">
          <h2 className="h-section">Collapse replay</h2>
          <label className="small muted" style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
            Run
            <select
              value={runId ?? ''}
              onChange={(e) => setParams({ run: e.target.value })}
              style={{ background: 'var(--surface)', color: 'var(--text)', border: '1px solid var(--line-strong)', borderRadius: 8, padding: '5px 8px' }}
            >
              {inv.runs.map((r) => (
                <option key={r.id} value={r.id}>
                  {shortRun(r.id, r.started_at)} · {r.phase?.toLowerCase()} · {fmtLoad(r.load_x)} · tail {fmtPct(r.stats.goodput_tail)}
                </option>
              ))}
            </select>
          </label>
        </div>
        {bundle ? (
          <ReplayPlayer
            bundle={bundle}
            overlay={fixBundle && fv.fix_run !== runId ? fixBundle : null}
            overlayLabel="verify run, fix applied"
            overlayNote={fv.fix_run_note}
            topoHeight={260}
            title={
              selRun ? (
                <span className="small muted">
                  <b style={{ color: 'var(--text)' }}>{shortRun(selRun.id, selRun.started_at)}</b>, {selRun.phase?.toLowerCase()}, {fmtLoad(selRun.load_x)} of the {fmtNum(inv.baseline_rps ?? 0)} rps baseline
                  {selRun.stats.first_collapse_t >= 0 && <>; below 50% from {selRun.stats.first_collapse_t} s</>}
                </span>
              ) : null
            }
          />
        ) : (
          <div className="stage empty">Loading replay</div>
        )}
      </section>

      <section className="f-section" id="edgemap">
        <div className="sec-head">
          <h2 className="h-section">Edge map</h2>
          <span className="muted small">
            {trace?.min_load != null && <>Edge trace minimum load {trace.min_load}x{trace.skipped ? `, trace skipped: ${trace.reason}` : `, ${trace.runs ?? 0} trace runs`}.</>}
          </span>
        </div>
        <div className={fv.edge_map ? 'two-col' : ''}>
          {!fv.edge_map && (
            <div className="muted small" style={{ marginBottom: 12 }}>
              No edge_map.json was recorded for this investigation, so there is no 2D region map. Below is every run that was measured.
            </div>
          )}
          {fv.edge_map && <div className="card" style={{ padding: 18 }}>
            <div className="small muted" style={{ marginBottom: 10 }}>
              Recorded 2D map {fv.edge_map ? `(${fv.edge_map.axes.map((a) => a.lever.replace(/_/g, ' ')).join(' by ')})` : ''}
            </div>
            {fv.edge_map ? (
              <>
                <EdgeMap data={fv.edge_map} onRun={selectRun} />
                {fv.edge_map.note && <div className="faint small" style={{ marginTop: 8 }}>{fv.edge_map.note}.</div>}
              </>
            ) : null}
          </div>}
          <div className="card" style={{ padding: 18 }}>
            <div className="small muted" style={{ marginBottom: 10 }}>Every measured run. Click a dot to replay it.</div>
            <RunScatter runs={inv.runs} selected={runId ?? undefined} onSelect={selectRun} frontier={trace?.min_load} wide={!fv.edge_map} />
          </div>
        </div>
      </section>

      <section className="f-section" id="mechanism">
        <div className="sec-head">
          <h2 className="h-section">Mechanism</h2>
          {card?.author && <span className="muted small">proposed by {card.author}{fv.provenance.hypothesis_source ? `, source ${String(fv.provenance.hypothesis_source)}` : ''}</span>}
        </div>
        <div className="two-col">
          <div>
            <p style={{ fontSize: 16, lineHeight: 1.6, marginTop: 0 }}>{card?.claim.replace(/\s*\(source=[^)]*\)\s*$/, '')}</p>
            {card?.falsifier && <p className="muted small"><b style={{ color: 'var(--text)' }}>Falsifier.</b> {card.falsifier}</p>}
            {(card?.evidence ?? []).map((ev, i) => <CodeExcerpt key={i} ev={ev} />)}
          </div>
          <div>
            <JudgeEvidence fv={fv} />
          </div>
        </div>
      </section>

      <section className="f-section" id="repro">
        <div className="sec-head">
          <h2 className="h-section">Repro</h2>
        </div>
        {fv.repro ? (
          <div className="two-col">
            <div>
              <div className="muted small">Run the recorded scenario against the fleet with one command:</div>
              <div className="code-block"><div className="code-body code"><div className="code-line"><span className="ln">$</span><span>{fv.repro.command}</span></div></div></div>
            </div>
            <div className="code-block" style={{ marginTop: 0 }}>
              <div className="code-head"><span className="path">{fv.repro.path}</span></div>
              <div className="code-body code">
                {JSON.stringify(fv.repro.scenario, null, 2).split('\n').map((l, i) => (
                  <div className="code-line" key={i}><span className="ln">{i + 1}</span><span>{l}</span></div>
                ))}
              </div>
            </div>
          </div>
        ) : (
          <div className="empty">No repro scenario was recorded.</div>
        )}
      </section>

      <section className="f-section" id="fix">
        <div className="sec-head">
          <h2 className="h-section">Fix</h2>
        </div>
        <div className="two-col">
          <div>{fv.fix ? <DiffView patch={fv.fix.patch} /> : <div className="empty">No fix.patch was recorded for this investigation.</div>}</div>
          <div>
            <BeforeAfter runs={inv.runs} />
            <VerifyRecord verify={fv.verify} traceMin={trace?.min_load} />
          </div>
        </div>
      </section>

      <footer className="prov" id="provenance">
        <dl><dt>Redline</dt><dd>{String(fv.provenance.redline_version ?? 'n/a')}</dd></dl>
        <dl><dt>Investigation</dt><dd><Link to={`/investigation/${inv.id}`}>{inv.id}</Link></dd></dl>
        <dl><dt>Target</dt><dd>{inv.target_ref || 'n/a'}</dd></dl>
        <dl><dt>Target commit</dt><dd>not recorded</dd></dl>
        <dl><dt>Profile, seed</dt><dd>{inv.profile ?? 'n/a'}, seed {inv.seed ?? 'n/a'}</dd></dl>
        <dl><dt>Hypothesis source</dt><dd>{String(fv.provenance.hypothesis_source || 'n/a')}</dd></dl>
        <dl><dt>Model tokens and spend</dt><dd>not recorded{inv.budget ? `; budget ${fmtNum(inv.budget.llm_tokens ?? 0)} tokens, $${inv.budget.llm_usd ?? 0}` : ''}</dd></dl>
        <dl><dt>Created</dt><dd>{inv.created_at ?? 'n/a'}</dd></dl>
        <dl style={{ gridColumn: '1 / -1' }}>
          <dt>Run IDs ({inv.runs.length})</dt>
          <dd className="run-links" style={{ marginTop: 6 }}>
            {inv.runs.map((r) => (
              <a key={r.id} href={`?run=${r.id}`} onClick={(e) => { e.preventDefault(); selectRun(r.id); }}>{r.id}</a>
            ))}
          </dd>
        </dl>
      </footer>
    </div>
  );
}

function JudgeEvidence({ fv }: { fv: FindingView }) {
  const bv = fv.baseline_verdict;
  if (!bv) return <div className="empty">No baseline verdict recorded.</div>;
  const th = bv.Thresholds ?? {};
  const m = bv.Metrics ?? {};
  const rows: [string, string, string][] = [
    ['Baseline goodput G0', fmtPct(Number(m.G0)), ''],
    ['Baseline p99', `${fmtNum(Number(m.P0MS), 1)} ms`, ''],
    ['Baseline variation', fmtNum(Number(m.BaselineCV), 3), `max ${th.BaselineCVMax}`],
    ['Min goodput in trigger', fmtPct(Number(m.MinGTrigger)), `stable needs ${th.StableFrac} x G0`],
    ['Seconds collapsed', fmtNum(Number(m.DurationCollapsedS)), `collapse needs ${th.CollapseWinS} s below ${th.CollapseFrac} x G0`],
    ['Recovery goodput', fmtPct(Number(m.GRec)), `recovered needs ${th.RecoveryFrac} x G0`],
    ['Generator lag', fmtNum(Number(m.GeneratorLagMax), 3), `max ${th.GeneratorLagMax}`],
  ];
  return (
    <div className="card" style={{ padding: 18 }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 12 }}>
        <div style={{ fontWeight: 600 }}>Judge on the baseline run</div>
        <span className={`chip ${bv.Class === 'STABLE' ? 'green' : bv.Class === 'INCONCLUSIVE' ? '' : 'red'}`}>{humanClass(bv.Class)}</span>
      </div>
      <div className="muted small" style={{ margin: '6px 0 10px' }}>{bv.Reason}.</div>
      <table className="ba-table">
        <tbody>
          {rows.map(([k, v, t]) => (
            <tr key={k}><td className="muted">{k}</td><td className="r num">{v}</td><td className="faint small">{t}</td></tr>
          ))}
        </tbody>
      </table>
      <div className="faint small" style={{ marginTop: 10 }}>Per-experiment verdicts are not written to disk by this engine version; the judge's baseline verdict is the one recorded.</div>
    </div>
  );
}

function median(xs: number[]): number {
  const s = [...xs].sort((a, b) => a - b);
  const m = Math.floor(s.length / 2);
  return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
}

// BeforeAfter groups measured runs by load level (0.1x bins): runs before
// the fix (baseline, test, trace) against verify runs with the fix applied.
export function BeforeAfter({ runs }: { runs: RunInfo[] }) {
  const rows = useMemo(() => {
    const bins = new Map<number, { pre: RunInfo[]; post: RunInfo[] }>();
    runs.forEach((r) => {
      if (r.load_x == null || r.stats.rows === 0) return;
      const k = Math.round(r.load_x * 10) / 10;
      const b = bins.get(k) ?? { pre: [], post: [] };
      (r.phase === 'VERIFY' ? b.post : b.pre).push(r);
      bins.set(k, b);
    });
    return [...bins.entries()].sort((a, b) => a[0] - b[0]);
  }, [runs]);
  const cell = (rs: RunInfo[], f: (r: RunInfo) => number, fmt: (x: number) => string) => (rs.length ? fmt(median(rs.map(f))) : 'not measured');
  return (
    <div className="card" style={{ padding: 18 }}>
      <div style={{ fontWeight: 600 }}>Before and after, by measured load</div>
      <div className="muted small" style={{ margin: '4px 0 10px' }}>Medians over runs in each 0.1x bin. Before: baseline, test, and trace runs. After: verify runs with the fix applied.</div>
      <table className="ba-table" data-testid="before-after">
        <thead>
          <tr><th>Load</th><th className="r">Goodput before</th><th className="r">Goodput after</th><th className="r">p99 before</th><th className="r">p99 after</th></tr>
        </thead>
        <tbody>
          {rows.map(([k, b]) => {
            const gb = b.pre.length ? median(b.pre.map((r) => r.stats.goodput_tail)) : null;
            const ga = b.post.length ? median(b.post.map((r) => r.stats.goodput_tail)) : null;
            return (
              <tr key={k}>
                <td className="num">{k.toFixed(1)}x</td>
                <td className="r num">{cell(b.pre, (r) => r.stats.goodput_tail, fmtPct)}</td>
                <td className={`r num ${gb != null && ga != null ? (ga > gb + 0.01 ? 'better' : ga < gb - 0.01 ? 'worse' : '') : 'faint'}`}>{cell(b.post, (r) => r.stats.goodput_tail, fmtPct)}</td>
                <td className="r num">{cell(b.pre, (r) => r.stats.p99_ms_median, (x) => `${fmtNum(x)} ms`)}</td>
                <td className={`r num ${b.post.length ? '' : 'faint'}`}>{cell(b.post, (r) => r.stats.p99_ms_median, (x) => `${fmtNum(x)} ms`)}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function VerifyRecord({ verify, traceMin }: { verify?: Record<string, unknown>; traceMin?: number }) {
  if (!verify) return null;
  const entries = Object.entries(verify).filter(([, v]) => typeof v !== 'object' || v === null);
  const edge = typeof verify.EdgePoint === 'number' ? (verify.EdgePoint as number) : undefined;
  const placeholder = edge != null && traceMin != null && Math.abs(edge - (traceMin + 0.5)) < 1e-9;
  return (
    <div className="card" style={{ padding: 18, marginTop: 16 }}>
      <div style={{ fontWeight: 600 }}>verify.json as recorded</div>
      <dl className="kv" style={{ marginTop: 10 }}>
        {entries.map(([k, v]) => (
          <div key={k} style={{ display: 'contents' }}>
            <dt>{k}</dt>
            <dd className="num">{String(v)}</dd>
          </div>
        ))}
      </dl>
      {placeholder && (
        <div className="error-box" style={{ marginTop: 12 }}>
          EdgePoint {edge} equals the trace minimum {traceMin} plus 0.5. It was not measured by a re-trace against the fixed fleet, so it is not shown as an edge move.
        </div>
      )}
    </div>
  );
}
