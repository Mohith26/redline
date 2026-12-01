// TrialList: every trial the engine ran, in order, with the judge's
// verdict, the recorded lever timing, matched mechanism signals, and OOM
// or infra-invalid marks. Values are copied from the trial records.

import { useState } from 'react';
import type { RunInfo } from '../lib/api';
import { fmtLoad, fmtNum, fmtPct, humanClass, verdictColor, verdictTone } from '../lib/format';

export function trialFlags(r: RunInfo): { label: string; tone: 'red' | 'amber' | '' ; title: string }[] {
  const t = r.trial;
  if (!t) return [];
  const out: { label: string; tone: 'red' | 'amber' | ''; title: string }[] = [];
  if (t.infra_invalid) out.push({ label: 'infra OOM, invalid', tone: 'amber', title: 'Redline infrastructure was OOM-killed during this trial, so it is not evidence' });
  const target = (t.oom_events ?? []).filter((o) => !o.infra);
  if (target.length) out.push({ label: `target OOM x${target.length}`, tone: 'red', title: target.map((o) => o.service).join(', ') });
  if (!t.complete) out.push({ label: 'running', tone: 'amber', title: 'rows are still streaming' });
  if (t.hysteresis_probe) out.push({ label: 'hysteresis probe', tone: '', title: 'load dropped to half, then back' });
  if (t.entry_restarts > 0) out.push({ label: `${t.entry_restarts} restarts`, tone: 'amber', title: 'entry replica restarts observed' });
  return out;
}

function leverLine(r: RunInfo): string {
  const t = r.trial;
  if (!t) return '';
  if (!t.trigger_on) return 'trigger off';
  const b = t.trigger_band;
  if (!b) return 'trigger on';
  const lv = (b.levers ?? []).join(', ');
  return `${lv || 'trigger'} on ${fmtNum(b.on_s, 1)} s to ${fmtNum(b.off_s, 1)} s`;
}

export function TrialList({ runs, selected, onSelect, highlight, earlier }: { runs: RunInfo[]; selected?: string | null; onSelect?: (id: string) => void; highlight?: Set<string>; earlier?: Set<string> }) {
  const [open, setOpen] = useState<string | null>(null);
  const trials = runs.filter((r) => r.trial);
  if (trials.length === 0) return <div className="empty">No trial records in this investigation.</div>;
  return (
    <div className="trials" data-testid="trial-list">
      {trials.map((r) => {
        const t = r.trial!;
        const isOpen = open === r.id;
        const seen = (t.signals ?? []).filter((s) => s.seen);
        return (
          <div key={r.id} className={`trial ${r.id === selected ? 'on' : ''} ${t.infra_invalid ? 'invalid' : ''} ${highlight?.has(r.id) ? 'hl' : ''}`}>
            <button type="button" className="trial-row" onClick={() => onSelect?.(r.id)} aria-label={`trial ${t.n}`}>
              <span className="sw" style={{ background: t.infra_invalid ? 'var(--text-3)' : verdictColor(t.verdict) }} />
              <span className="trial-n num">{t.n}</span>
              <span className="trial-kind">{t.kind.replace(/_/g, ' ')}</span>
              <span className={`chip ${t.infra_invalid ? '' : verdictTone(t.verdict)}`}>{t.verdict ? humanClass(t.verdict) : 'no verdict yet'}</span>
              <span className="muted small num hide-n">{fmtLoad(r.load_x)}</span>
              <span className="muted small hide-n trial-lever">{leverLine(r)}</span>
              <span className="muted small num hide-n">low {fmtPct(r.stats.goodput_min)}</span>
              <span className="flags">
                {seen.length > 0 && <span className="chip green" title={seen.map((s) => s.detail).join('; ')}>{seen.length} signal{seen.length === 1 ? '' : 's'}</span>}
                {earlier?.has(r.id) && <span className="chip" title="Run in an earlier FIX and VERIFY round of this resumed investigation, against a different patch; the recorded verify.json does not count it">earlier fix round</span>}
                {trialFlags(r).map((f) => (
                  <span key={f.label} className={`chip ${f.tone}`} title={f.title}>{f.label}</span>
                ))}
              </span>
            </button>
            <button type="button" className="trial-more" aria-expanded={isOpen} onClick={() => setOpen(isOpen ? null : r.id)} aria-label={`details for trial ${t.n}`}>
              <svg width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" style={{ transform: isOpen ? 'rotate(180deg)' : undefined, transition: 'transform .15s' }}><path d="M3 4.5l3 3 3-3" /></svg>
            </button>
            {isOpen && (
              <div className="trial-detail">
                <div className="small"><b>Judge.</b> <span className="muted">{t.reason || 'no reason recorded'}.</span></div>
                <div className="small muted" style={{ marginTop: 4 }}>
                  seed {t.seed}, held load {fmtLoad(t.load_L)}{t.surge !== 1 ? `, surge ${fmtLoad(t.surge)}` : ''}, trigger {t.trigger_s} s, wall {fmtNum(t.wall_s)} s{t.replicas ? `, ${t.replicas} replicas behind rl-lb` : ''}
                  {t.trigger_band && `; band from ${t.trigger_band.source}`}
                </div>
                {t.metrics && (
                  <div className="small muted" style={{ marginTop: 4 }}>
                    G0 {fmtPct(Number(t.metrics.G0))}, min in trigger {fmtPct(Number(t.metrics.MinGTrigger))}, collapsed {fmtNum(Number(t.metrics.DurationCollapsedS))} s, recovery {fmtPct(Number(t.metrics.GRec))}
                  </div>
                )}
                {(t.signals ?? []).length > 0 && (
                  <ul className="sig-list">
                    {t.signals!.map((s) => (
                      <li key={s.signal} className={s.seen ? 'seen' : ''}><b>{s.signal.replace(/_/g, ' ')}</b> {s.seen ? 'seen' : 'not seen'}<span className="muted">{s.detail ? `: ${s.detail}` : ''}</span></li>
                    ))}
                  </ul>
                )}
                <ol className="ev-list">
                  {t.events.map((e, i) => (
                    <li key={i} className={e.ok || e.action === 'skip' ? '' : 'bad'}>
                      <span className="num">{fmtNum(e.at_s, 1)} s</span> {e.id} {e.name.replace(/_/g, ' ')} {e.action}{e.detail ? `: ${e.detail}` : ''}{e.error ? `: ${e.error}` : ''}
                    </li>
                  ))}
                  {(t.oom_events ?? []).map((o, i) => (
                    <li key={`o${i}`} className="bad">OOM kill: {o.service}{o.infra ? ' (Redline infrastructure)' : ''}</li>
                  ))}
                </ol>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
