// Finding page (Section 4.3). Every number shown is read from the
// investigation's artifacts or computed from its measured runs.

import { useEffect, useMemo, useState } from 'react';
import { Link, useParams, useSearchParams } from 'react-router-dom';
import { dataSource, type FindingView, type RunInfo, type SignalResult } from '../lib/api';
import type { ReplayBundle } from '../types/replay';
import { ReplayPlayer } from '../components/ReplayPlayer';
import { EdgeMap } from '../components/EdgeMap';
import { RunScatter } from '../components/RunScatter';
import { CodeExcerpt } from '../components/CodeExcerpt';
import { DiffView } from '../components/DiffView';
import { TrialList } from '../components/TrialList';
import { ModelLedger } from '../components/ModelLedger';
import { SignalList } from '../components/SignalList';
import { ErrorNote } from '../components/Note';
import { fmtDate, fmtDuration, fmtLoad, fmtNum, fmtPct, fmtTokens, humanClass, shortRun, displayRef } from '../lib/format';

export function FindingPage({ demo }: { demo?: boolean } = {}) {
  const { id = '' } = useParams();
  const src = useMemo(() => dataSource(demo ? id : undefined), [demo, id]);
  const [params, setParams] = useSearchParams();
  const [fv, setFv] = useState<FindingView | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [fixBundle, setFixBundle] = useState<ReplayBundle | null>(null);
  const runParam = params.get('run');

  useEffect(() => {
    src.finding(id).then(setFv).catch((e) => setErr((e as Error).message));
  }, [id, src]);

  const inv = fv?.investigation;
  const runId = runParam ?? inv?.key_run ?? null;

  useEffect(() => {
    if (!inv || !runId) return;
    setBundle(null);
    src.replay(inv.id, runId).then(setBundle).catch((e) => setErr((e as Error).message));
  }, [inv?.id, runId, src]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!inv || !fv?.fix_run) return;
    src.replay(inv.id, fv.fix_run).then(setFixBundle).catch(() => setFixBundle(null));
  }, [inv?.id, fv?.fix_run, src]); // eslint-disable-line react-hooks/exhaustive-deps

  const selectRun = (r: string) => {
    setParams({ run: r }, { replace: false });
    document.getElementById('replay')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  };

  if (err) return <div className="page"><ErrorNote msg={err} /></div>;
  if (!fv || !inv) return <div className="page"><div className="empty">Loading finding</div></div>;

  const f = fv.finding;
  const card = fv.cards.find((c) => c.state === 'confirmed') ?? fv.cards[0];
  const confirmed = f.confirmed === true;
  const status = String(f.status ?? inv.status ?? '');
  const confs = (Array.isArray(f.confirmations) ? f.confirmations : []) as { run_id?: string; timeseries?: string; verdict_class?: string }[];
  const nConf = confs.length;
  const confRuns = new Set(confs.map((c) => (c.timeseries ?? '').split('/').pop()?.replace(/\.json$/, '') ?? ''));
  const ctrlRuns = new Set(card?.control_runs ?? []);
  const selRun = inv.runs.find((r) => r.id === runId);
  const keyRun = inv.runs.find((r) => r.id === inv.key_run);
  const trace = fv.edge_trace as { min_load?: number; runs?: number; skipped?: boolean; reason?: string; levers?: TraceLever[]; redline_tuple?: Record<string, unknown> } | undefined;
  const hasTrials = inv.runs.some((r) => r.trial);
  const prefix = demo ? `/demo/${inv.id}` : '';
  const summary = headlineIsEmpty(f.headline) ? trialSummary(inv.target, confs, keyRun, f) : null;
  const verify = (fv.verify ?? fv.ledger?.verify) as VerifyRec | undefined;
  const verifyRan = (verify?.repeats ?? 0) > 0 && (verify?.trials ?? []).length > 0;
  const earlier = new Set(fv.earlier_verify_runs ?? []);
  const overlayOn = params.get('fix') === '1';

  return (
    <div className="page">
      {demo && (
        <div className="demo-bar">
          <span>A recorded investigation, replayed from its exported artifacts in this tab.</span>
          <Link className="tlink" to={prefix}>Watch it run</Link>
        </div>
      )}
      <header className="f-head">
        <div className="meta-line" data-testid="finding-meta">
          {metaParts({
            target: inv.target,
            confirmed,
            status,
            cls: card?.class,
            method: fv.ledger?.method,
            fix: verifyRan ? (verify!.accepted ? 'accepted' : 'rejected') : verify?.fix_status === 'skipped' ? 'skipped' : undefined,
            date: fmtDate(inv.created_at),
          })}
        </div>
        {summary ? (
          <h1 className="h-headline" data-testid="headline">{summary}</h1>
        ) : (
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
        )}
        <p className="status-note">
          {summary && <>The engine wrote no redline tuple for this finding ({trace?.skipped ? `edge trace skipped: ${trace.reason}` : 'no traced edge'}), so this sentence is assembled from the trial records. </>}
          {confirmed
            ? `The judge recorded ${nConf} confirming ${nConf === 1 ? 'trial' : 'trials'}${f.control_runs != null ? `; the control was stable in ${String(f.control_stable)} of ${String(f.control_runs)}` : ''}.`
            : `The engine's summary of the tested hypothesis; the judge recorded ${nConf} confirming trials. Below is what was measured.`}
        </p>
      </header>

      <nav className="toc" aria-label="sections">
        <a href="#replay">Collapse replay</a>
        {hasTrials && <a href="#trials">Trials</a>}
        <a href="#edgemap">Edge map</a>
        <a href="#mechanism">Mechanism</a>
        <a href="#fix">Fix and verify</a>
        <a href="#agents">Agents</a>
        <a href="#repro">Repro</a>
        <a href="#provenance">Provenance</a>
      </nav>

      <section className="f-section" id="replay" style={{ marginTop: 20 }}>
        <div className="sec-head">
          <h2 className="h-section">Collapse replay</h2>
          <label className="small muted" style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
            Run
            <select className="run-select" value={runId ?? ''} onChange={(e) => setParams({ run: e.target.value })}>
              {inv.runs.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.trial
                    ? `${shortRun(r.id)} · ${humanClass(r.trial.verdict) || 'running'} · ${fmtLoad(r.load_x)}${r.trial.infra_invalid ? ' · infra invalid' : ''}`
                    : `${shortRun(r.id, r.started_at)} · ${r.phase?.toLowerCase()} · ${fmtLoad(r.load_x)} · tail ${fmtPct(r.stats.goodput_tail)}`}
                </option>
              ))}
            </select>
          </label>
        </div>
        {bundle ? (
          <ReplayPlayer
            bundle={bundle}
            overlay={fixBundle && fv.fix_run !== runId ? fixBundle : null}
            overlayLabel={verifyRan && !verify!.accepted ? 'verify run, fix applied, rejected' : 'verify run, fix applied'}
            overlayNote={fv.fix_run_note}
            overlayTone={verifyRan && !verify!.accepted ? 'red' : 'green'}
            overlayOn={overlayOn}
            topoHeight={280}
            title={
              selRun ? (
                <span className="small muted">
                  <b style={{ color: 'var(--text)' }}>{shortRun(selRun.id, selRun.started_at)}</b>
                  {selRun.trial ? (
                    <>
                      , judge: {humanClass(selRun.trial.verdict)}, {fmtLoad(selRun.load_x)} of the {fmtNum(inv.baseline_rps ?? 0)} rps baseline in the trigger band
                      {confRuns.has(selRun.id) && <>, a confirming trial</>}
                      {ctrlRuns.has(selRun.id) && <>, a control trial</>}
                    </>
                  ) : (
                    <>, {selRun.phase?.toLowerCase()}, {fmtLoad(selRun.load_x)} of the {fmtNum(inv.baseline_rps ?? 0)} rps baseline</>
                  )}
                  {selRun.stats.first_collapse_t >= 0 && <>; below 50% from {selRun.stats.first_collapse_t} s</>}
                </span>
              ) : null
            }
          />
        ) : (
          <div className="stage empty">Loading replay</div>
        )}
      </section>

      {hasTrials && (
        <section className="f-section" id="trials">
          <div className="sec-head">
            <h2 className="h-section">Trials</h2>
            <span className="muted small">
              {inv.runs.length} trials{fv.ledger?.run_budget ? ` of a ${fv.ledger.run_budget} run budget` : ''}. Orange edge: a confirming trial. Expand a row for the judge's reason and every lever action.
            </span>
          </div>
          <TrialList runs={inv.runs} selected={runId} onSelect={selectRun} highlight={confRuns} earlier={earlier} />
        </section>
      )}

      <section className="f-section" id="edgemap">
        <div className="sec-head">
          <h2 className="h-section">Edge map</h2>
          <span className="muted small">
            {trace?.skipped ? `Edge trace skipped: ${trace.reason}.` : trace?.min_load != null ? `Edge trace minimum load ${trace.min_load}x, ${trace.runs ?? 0} trace runs.` : ''}
          </span>
        </div>
        {trace?.levers && trace.levers.length > 0 && <TraceTable levers={trace.levers} />}
        <div className={fv.edge_map ? 'two-col' : ''} style={{ marginTop: trace?.levers?.length ? 16 : 0 }}>
          {!fv.edge_map && (
            <div className="muted small" style={{ marginBottom: 12 }}>
              No edge_map.json was recorded for this investigation, so there is no 2D region map. Below is every run that was measured.
            </div>
          )}
          {fv.edge_map && (
            <div className="card" style={{ padding: 18 }}>
              <div className="small muted" style={{ marginBottom: 10 }}>
                Recorded 2D map ({fv.edge_map.axes.map((a) => a.lever.replace(/_/g, ' ')).join(' by ')}), {fv.edge_map.cells_measured_shown ?? 0} of {fv.edge_map.cells_total ?? 0} cells measured
              </div>
              <EdgeMap data={fv.edge_map} onRun={selectRun} />
              {fv.edge_map.note && <div className="faint small" style={{ marginTop: 8 }}>{fv.edge_map.note}.</div>}
            </div>
          )}
          <div className="card" style={{ padding: 18 }}>
            <div className="small muted" style={{ marginBottom: 10 }}>Every measured run. Click a dot to replay it.</div>
            <RunScatter runs={inv.runs} selected={runId ?? undefined} onSelect={selectRun} frontier={trace?.min_load} wide={!fv.edge_map} />
          </div>
        </div>
      </section>

      <section className="f-section" id="mechanism">
        <div className="sec-head">
          <h2 className="h-section">Mechanism</h2>
          {card?.author && <span className="muted small">proposed by {card.author}{card.source ? `, source ${card.source}` : fv.provenance.hypothesis_source ? `, source ${String(fv.provenance.hypothesis_source)}` : ''}</span>}
        </div>
        <div className="two-col">
          <div>
            <p style={{ fontSize: 17, lineHeight: 1.65, marginTop: 0, color: 'var(--ink)' }}>{String(f.mechanism_paragraph ?? card?.claim ?? '').replace(/\s*\(source=[^)]*\)\s*$/, '')}</p>
            {f.mechanism_paragraph_source != null && <p className="faint small">Paragraph source: {String(f.mechanism_paragraph_source)}</p>}
            {card?.falsifier && <p className="muted small"><b style={{ color: 'var(--text)' }}>Falsifier.</b> {card.falsifier}</p>}
            {(card?.evidence ?? []).map((ev, i) => <CodeExcerpt key={i} ev={ev} />)}
            {(card?.evidence ?? []).length === 0 && <p className="muted small">This hypothesis cites no code: it came from {card?.source ?? 'a search method'}, which samples the lever space without reading the source.</p>}
          </div>
          <div>
            {keyRun?.trial ? <TrialJudge run={keyRun} claimed={card?.claimed_signals} outcomeSignals={card?.signals} reason={card?.reason} /> : <JudgeEvidence fv={fv} />}
          </div>
        </div>
      </section>

      <section className="f-section" id="fix">
        <div className="sec-head">
          <h2 className="h-section">Fix and verify</h2>
          {fv.fix?.status && <span className="muted small">fixer status {fv.fix.status}{fv.fix.reason ? (fv.fix.status === 'applied' ? `; the fixer's rationale: ${fv.fix.reason}` : `: ${fv.fix.reason}`) : ''}</span>}
        </div>
        {verifyRan && verify!.accepted && (
          <p className="muted small" data-testid="verify-scope" style={{ marginTop: 0, maxWidth: 860 }}>
            VERIFY accepted this patch because the recorded failure no longer reproduced at the confirming trigger and the re-trace found the edge moved. It does not check that the patch changes the mechanism the hypothesis named, or that it is safe to ship: read the diff.
          </p>
        )}
        <div className="two-col">
          <div>
            {fv.fix?.patch ? (
              <DiffView patch={fv.fix.patch} />
            ) : (
              <div className="empty">{fv.fix?.status ? `No patch: the fixer ${fv.fix.status === 'skipped' ? 'was skipped' : `ended ${fv.fix.status}`}${fv.fix.reason ? ` (${fv.fix.reason})` : ''}.` : 'No fix.patch was recorded for this investigation.'}</div>
            )}
            {(fv.ledger?.fix?.attempts ?? []).length > 0 && (
              <div className="card" style={{ padding: 14, marginTop: 12 }}>
                <div className="pt">Fixer attempts</div>
                {fv.ledger!.fix!.attempts!.map((a) => (
                  <div key={a.n} className="small muted" style={{ marginTop: 6 }} title={a.error || undefined}>
                    attempt {a.n}: {a.error ? `failed, ${clip(a.error)}` : 'applied'}; {fmtNum(a.tokens)} tokens{a.rationale ? `. ${a.rationale}` : ''}
                  </div>
                ))}
              </div>
            )}
          </div>
          <div>
            <VerifyPanel verify={verify} runs={inv.runs} />
            {!hasTrials && <BeforeAfter runs={inv.runs} />}
          </div>
        </div>
      </section>

      {hasTrials && verifyRan && (
        <section className="f-section" id="fix-trials" style={{ paddingTop: 0 }}>
          <VerifyTrials runs={inv.runs} before={confRuns} after={new Set(fv.verify_runs ?? [])} keyRun={inv.key_run} fixRun={fv.fix_run} onSelect={(r) => { setParams({ run: r, fix: '1' }); document.getElementById('replay')?.scrollIntoView({ behavior: 'smooth', block: 'start' }); }} />
          {earlier.size > 0 && (
            <p className="faint small" data-testid="earlier-verify" style={{ marginTop: 10 }}>
              {earlier.size} more verify {earlier.size === 1 ? 'trial' : 'trials'} ({[...earlier].map((r) => inv.runs.find((x) => x.id === r)?.trial?.n ?? r).join(', ')}) came from earlier FIX and VERIFY rounds of this resumed investigation, against a different patch. This verify.json does not count them; they are marked "earlier fix round" in the trial list.
            </p>
          )}
        </section>
      )}

      <section className="f-section" id="agents">
        <div className="sec-head">
          <h2 className="h-section">Agents</h2>
          {fv.ledger?.wall_s != null && <span className="muted small">investigation wall time {fmtDuration(fv.ledger.wall_s)}</span>}
        </div>
        {earlier.size > 0 && (
          <p className="faint small" style={{ marginTop: 0 }}>
            This investigation was resumed for later FIX and VERIFY rounds; llm_calls.json holds the model calls of its last resume only. The fixer's tokens for the recorded patch are under Fixer attempts above.
          </p>
        )}
        <ModelLedger ledger={fv.ledger} />
      </section>

      <section className="f-section" id="repro">
        <div className="sec-head">
          <h2 className="h-section">Repro</h2>
        </div>
        {fv.repro ? (
          <div className="two-col">
            <div>
              <div className="muted small">Rerun the recorded scenario:</div>
              <div className="code-block"><div className="code-body code"><div className="code-line"><span className="ln">$</span><span style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}>{fv.repro.command}</span></div></div></div>
            </div>
            <div className="code-block" style={{ marginTop: 0 }}>
              <div className="code-head"><span className="path">{fv.repro.path}</span></div>
              <div className="code-body code" style={{ maxHeight: 420, overflow: 'auto' }}>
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

      <footer className="prov" id="provenance">
        <dl><dt>Redline</dt><dd>{String(fv.provenance.redline_version ?? 'n/a')}</dd></dl>
        <dl><dt>Investigation</dt><dd>{demo ? inv.id : <Link to={`/investigation/${inv.id}`}>{inv.id}</Link>}</dd></dl>
        <dl><dt>Target</dt><dd>{displayRef(inv.target_ref) || 'n/a'}</dd></dl>
        <dl><dt>Target commit</dt><dd>not recorded</dd></dl>
        <dl><dt>Profile, seed</dt><dd>{inv.profile ?? 'n/a'}, seed {inv.seed ?? 'n/a'}</dd></dl>
        <dl><dt>Hypothesis source</dt><dd>{card?.source || String(fv.provenance.hypothesis_source || 'n/a')}</dd></dl>
        <dl><dt>Model tokens and spend</dt><dd>{fv.ledger?.llm_totals ? `${fmtTokens(fv.ledger.llm_totals.total_tokens)} tokens in ${fv.ledger.llm_totals.calls} calls, $${fv.ledger.llm_totals.usd.toFixed(2)}${fv.ledger.model && fv.ledger.llm !== 'none' ? `, ${fv.ledger.model}` : ''}` : 'not recorded'}</dd></dl>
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

// metaParts folds target, verdict, mechanism class, method, fix, and date
// into one quiet line. Labels are the same honest ones the chips carried:
// the class is the one the agent's hypothesis named, and a fix is
// "accepted by VERIFY", not "correct".
function metaParts(m: { target: string; confirmed: boolean; status: string; cls?: string; method?: string; fix?: 'accepted' | 'rejected' | 'skipped'; date: string }) {
  const parts: React.ReactNode[] = [<b key="t">{m.target}</b>];
  if (m.confirmed) {
    parts.push(
      m.status === 'CONFIRMED_UNEXPLAINED' ? (
        <span key="v" className="on" title="The judge confirmed the collapse, but none of the mechanism signals the hypothesis named appeared in the data (Section 8.4)">confirmed, mechanism unexplained</span>
      ) : (
        <span key="v" className="on">confirmed by the judge</span>
      ),
    );
  } else {
    parts.push(<span key="v">not confirmed</span>);
  }
  if (m.cls && m.method === 'sweep') parts.push(<span key="c" title="Sweep search samples the lever space without a model and names no mechanism">no mechanism named (sweep)</span>);
  else if (m.cls) parts.push(<span key="c" data-testid="agent-class" title="The mechanism class as the agent's hypothesis named it. Redline does not check it against any known answer.">class named by the agent: {humanClass(m.cls).toLowerCase()}</span>);
  if (m.method) parts.push(<span key="m">method {m.method === 'team' ? 'agent team' : m.method.replace(/_/g, ' ')}</span>);
  if (m.fix === 'accepted') parts.push(<span key="f">fix accepted by VERIFY</span>);
  else if (m.fix === 'rejected') parts.push(<span key="f">fix rejected by VERIFY</span>);
  else if (m.fix === 'skipped') parts.push(<span key="f">detect only, no fix</span>);
  parts.push(<span key="d">{m.date}</span>);
  return parts.flatMap((p, i) => (i ? [<span key={`s${i}`} className="sep" aria-hidden>·</span>, p] : [p]));
}

interface TraceLever {
  lever: string;
  benign_end: number;
  confirming_value: number;
  range_max: number;
  edge: number;
  safe_neighbor: number;
  margin: number;
  runs: number;
  boundary_repeat_bad: boolean;
}

function TraceTable({ levers }: { levers: TraceLever[] }) {
  return (
    <div className="card" style={{ padding: 18 }}>
      <div className="pt">Edge trace, one lever at a time</div>
      <table className="ba-table" style={{ marginTop: 10 }} data-testid="trace-table">
        <thead>
          <tr><th>Lever</th><th className="r">Confirmed at</th><th className="r">Edge (still bad)</th><th className="r">Safe neighbor</th><th className="r">Runs</th><th>Boundary repeat</th></tr>
        </thead>
        <tbody>
          {levers.map((l) => (
            <tr key={l.lever}>
              <td>{l.lever.replace(/_/g, ' ')}</td>
              <td className="r num">{l.confirming_value}</td>
              <td className="r num">{l.edge}</td>
              <td className="r num">{l.safe_neighbor}</td>
              <td className="r num">{l.runs}</td>
              <td>{l.boundary_repeat_bad ? 'bad again' : 'not bad on repeat'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// clip shortens a long fixer error (compiler output with numbered source)
// to its first lines; the full text is in the row's tooltip.
function clip(e: string): string {
  const one = e.replace(/\s+/g, ' ').trim();
  return one.length > 180 ? `${one.slice(0, 177)}...` : one;
}

function headlineIsEmpty(h: unknown): boolean {
  const s = String(h ?? '').trim();
  return s === '' || /with \.$/.test(s) || !/\d/.test(s);
}

// trialSummary assembles a sentence from the finding's recorded counts and
// the key trial's measured values only.
function trialSummary(target: string, confs: { verdict_class?: string }[], kr: RunInfo | undefined, f: Record<string, unknown>): string {
  const v = humanClass(confs[0]?.verdict_class ?? kr?.trial?.verdict ?? '').toLowerCase();
  const parts = [`${target}: ${v || 'bad verdict'} in ${confs.length} confirming ${confs.length === 1 ? 'trial' : 'trials'}`];
  if (kr?.load_x) parts.push(`at ${fmtLoad(kr.load_x)} measured load`);
  const lv = kr?.trial?.trigger_band?.levers?.filter((l) => !l.startsWith('L1 ')) ?? [];
  if (lv.length) parts.push(`with ${lv.map((l) => l.replace(/^L\d+ /, '').replace(/_/g, ' ')).join(', ')}`);
  let s = parts.join(' ');
  if (f.control_runs != null) s += `; control stable in ${String(f.control_stable)} of ${String(f.control_runs)}`;
  return s + '.';
}

function TrialJudge({ run, claimed, outcomeSignals, reason }: { run: RunInfo; claimed?: string[]; outcomeSignals?: SignalResult[]; reason?: string }) {
  const t = run.trial!;
  const m = t.metrics ?? {};
  const rows: [string, string][] = [
    ['Baseline goodput G0', fmtPct(Number(m.G0))],
    ['Baseline p99', `${fmtNum(Number(m.P0MS), 1)} ms`],
    ['Baseline variation', fmtNum(Number(m.BaselineCV), 3)],
    ['Min goodput in trigger', fmtPct(Number(m.MinGTrigger))],
    ['Seconds collapsed', fmtNum(Number(m.DurationCollapsedS))],
    ['Recovery goodput', fmtPct(Number(m.GRec))],
    ['Generator lag, worst tick', fmtNum(Number(m.GeneratorLagMax), 3)],
  ];
  return (
    <div className="card" style={{ padding: 18 }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 12 }}>
        <div className="pt">Judge on {shortRun(run.id)}</div>
        <span className={`chip ${t.verdict === 'STABLE' ? 'green' : t.verdict === 'INCONCLUSIVE' ? '' : 'red'}`}>{humanClass(t.verdict)}</span>
      </div>
      <div className="muted small" style={{ margin: '6px 0 10px' }}>{t.reason}.</div>
      <table className="ba-table">
        <tbody>
          {rows.map(([k, v]) => (
            <tr key={k}><td className="muted">{k}</td><td className="r num">{v}</td></tr>
          ))}
        </tbody>
      </table>
      <div className="pt" style={{ marginTop: 18 }}>Mechanism signals</div>
      <SignalList claimed={claimed} results={outcomeSignals ?? t.signals} />
      {reason && <div className="faint small" style={{ marginTop: 10 }}>Outcome: {reason}.</div>}
    </div>
  );
}

export interface VerifyRec {
  accepted?: boolean;
  reason?: string;
  fix_status?: string;
  bad_repeats?: number;
  repeats?: number;
  trials?: number[];
  before?: Record<string, number>;
  after?: Record<string, number>;
  retrace_lever?: string;
  retrace_probe?: number;
  retrace_verdict?: string;
  edge_before?: number;
  edge_after_lower_bound?: number;
  edge_moved?: boolean;
  EdgePoint?: number;
}

export function VerifyPanel({ verify, runs }: { verify?: VerifyRec; runs?: RunInfo[] }) {
  if (!verify) return <div className="empty">No verify record.</div>;
  const tset = new Set(verify.trials ?? []);
  const repeatsRun = (runs ?? []).filter((r) => r.trial && tset.has(r.trial.n) && r.trial.kind === 'verify_trigger').length || (verify.trials ?? []).length;
  if (verify.EdgePoint !== undefined) return <VerifyRecord verify={verify as Record<string, unknown>} />;
  const keys = Array.from(new Set([...Object.keys(verify.before ?? {}), ...Object.keys(verify.after ?? {})]));
  const ran = (verify.repeats ?? 0) > 0;
  return (
    <div className="card" style={{ padding: 18 }} data-testid="verify">
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 12 }}>
        <div className="pt">Verify</div>
        {ran ? (
          <span className={`chip ${verify.accepted ? 'green' : 'red'}`}>{verify.accepted ? 'Fix accepted' : 'Fix rejected'}</span>
        ) : (
          <span className="chip">Not run</span>
        )}
      </div>
      <div className="muted small" style={{ marginTop: 6 }}>{verify.reason}</div>
      {ran && (
        <div className="verify-grid">
          <div className="cell">
            <div className="k">Bad verdict with the fix</div>
            <div className="v num">{verify.bad_repeats} of {repeatsRun}</div>
            {repeatsRun < (verify.repeats ?? 0) && <div className="faint small">repeats at the confirming trigger; stops at the first bad one ({verify.repeats} planned)</div>}
            {repeatsRun >= (verify.repeats ?? 0) && <div className="faint small">repeats at the confirming trigger</div>}
          </div>
          {verify.retrace_lever && (
            <div className="cell"><div className="k">Re-trace on {verify.retrace_lever.replace(/_/g, ' ')}, last probe</div><div className="v num">{verify.retrace_probe}</div><div className="faint small">judge: {humanClass(verify.retrace_verdict)}</div></div>
          )}
          {verify.edge_before != null && (
            <div className="cell"><div className="k">Edge before, after (lower bound)</div><div className="v num">{verify.edge_before} to {verify.edge_after_lower_bound ?? 'n/a'}</div><div className="faint small">{verify.edge_moved ? 'edge moved toward harsher conditions' : 'edge did not move'}</div></div>
          )}
        </div>
      )}
      {keys.length > 0 && (
        <table className="ba-table" style={{ marginTop: 12 }} data-testid="verify-before-after">
          <thead><tr><th>Metric</th><th className="r">Before</th><th className="r">After</th></tr></thead>
          <tbody>
            {keys.map((k) => (
              <tr key={k}><td className="muted">{k.replace(/_/g, ' ')}</td><td className="r num">{fmtNum(verify.before?.[k] ?? NaN, 3)}</td><td className="r num">{fmtNum(verify.after?.[k] ?? NaN, 3)}</td></tr>
            ))}
          </tbody>
        </table>
      )}
      {(verify.trials ?? []).length > 0 && <div className="faint small" style={{ marginTop: 8 }}>Verify trials: {verify.trials!.join(', ')}</div>}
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
        <div className="pt">Judge on the baseline run</div>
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
      <div className="pt">Before and after, by measured load</div>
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
      <div className="pt">verify.json as recorded</div>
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

// VerifyTrials puts the confirming trials (before the fix) next to the
// verify trials verify.json counts (after the fix), each with its judge
// verdict and measured goodput.
export function VerifyTrials({ runs, before, after, keyRun, fixRun, onSelect }: { runs: RunInfo[]; before: Set<string>; after: Set<string>; keyRun?: string; fixRun?: string; onSelect?: (id: string) => void }) {
  const rows = runs.filter((r) => r.trial && (before.has(r.id) || after.has(r.id)));
  if (rows.length === 0) return null;
  const setting = (r: RunInfo) => {
    const t = r.trial!;
    if (!t.trigger_on) return 'trigger off';
    const lv = (t.trigger_band?.levers ?? []).join(', ');
    const set = t.trigger ? Object.entries(t.trigger).filter(([, v]) => typeof v === 'number').map(([k, v]) => `${k.replace(/_/g, ' ')} ${v}`).join(', ') : '';
    return [lv, set].filter(Boolean).join('; ') || 'trigger on';
  };
  return (
    <div className="card" style={{ padding: 18, overflowX: 'auto' }}>
      <div className="pt">Before and after the fix, trial by trial</div>
      <div className="muted small" style={{ margin: '4px 0 10px' }}>Before: the trials the judge counted as confirming. After: the verify trials in verify.json, run on the patched fleet. Click a row to replay it.</div>
      <table className="ba-table" data-testid="verify-trials">
        <thead>
          <tr><th></th><th>Trial</th><th>Kind</th><th>Trigger</th><th className="r">Load</th><th>Judge</th><th className="r">Lowest goodput</th><th className="r">Goodput at end</th></tr>
        </thead>
        <tbody>
          {rows.map((r) => {
            const t = r.trial!;
            const bad = t.verdict !== 'STABLE';
            return (
              <tr key={r.id} style={{ cursor: onSelect ? 'pointer' : undefined }} onClick={() => onSelect?.(r.id)}>
                <td className="small">{before.has(r.id) ? 'before' : 'after'}{r.id === keyRun ? ', key' : r.id === fixRun ? ', overlay' : ''}</td>
                <td className="num">{t.n}</td>
                <td className="small">{t.kind.replace(/_/g, ' ')}</td>
                <td className="small muted">{setting(r)}</td>
                <td className="r num">{fmtLoad(r.load_x)}</td>
                <td className={bad ? 'worse' : 'better'}>{humanClass(t.verdict)}</td>
                <td className="r num">{fmtPct(r.stats.goodput_min)}</td>
                <td className="r num">{fmtPct(r.stats.goodput_tail)}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
