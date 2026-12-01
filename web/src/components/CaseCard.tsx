import type { CaseCard as Card } from '../lib/api';
import { CodeExcerpt } from './CodeExcerpt';
import { humanClass, shortRun } from '../lib/format';

const stateChip: Record<Card['state'], { label: string; cls: string }> = {
  suspected: { label: 'Suspected', cls: '' },
  testing: { label: 'Testing', cls: 'amber live' },
  tested: { label: 'Tested', cls: '' },
  confirmed: { label: 'Confirmed', cls: 'red' },
  not_confirmed: { label: 'Not confirmed', cls: '' },
  refuted: { label: 'Refuted', cls: 'green' },
  not_tested: { label: 'Not tested', cls: '' },
};

function ClassIcon({ cls }: { cls: string }) {
  const c = cls.toLowerCase();
  // Small line glyphs per mechanism family.
  let d = 'M4 9h10';
  if (c.includes('retry')) d = 'M4 6h8a3 3 0 010 6H6m0 0l2-2m-2 2l2 2';
  else if (c.includes('lock')) d = 'M6 8V6a3 3 0 016 0v2M5 8h8v6H5z';
  else if (c.includes('pool') || c.includes('queue')) d = 'M4 5h10M4 9h10M4 13h10';
  else if (c.includes('cache')) d = 'M4 5c0-1.5 10-1.5 10 0v8c0 1.5-10 1.5-10 0zM4 9c0 1.5 10 1.5 10 0';
  else if (c.includes('timeout')) d = 'M9 4a5 5 0 100 10 5 5 0 000-10zm0 2v3l2 1';
  return (
    <span className="class-ico" aria-hidden>
      <svg width="18" height="18" viewBox="0 0 18 18" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round">
        <path d={d} />
      </svg>
    </span>
  );
}

export function CaseCardView({ card, onRun, runsMeta, maxEvidence = 2 }: { card: Card; onRun?: (id: string) => void; runsMeta?: Record<string, string | undefined>; maxEvidence?: number }) {
  let st = stateChip[card.state] ?? { label: card.state, cls: '' };
  if (card.state === 'confirmed' && card.status === 'CONFIRMED_UNEXPLAINED') st = { label: 'Confirmed, unexplained', cls: 'amber' };
  if (card.state === 'not_confirmed' && card.status) st = { label: humanClass(card.status), cls: '' };
  const seen = (card.signals ?? []).filter((s) => s.seen);
  const claim = card.claim.replace(/\s*\(source=[^)]*\)\s*$/, '');
  const applied = (card.levers ?? []).filter((l) => l.applied !== undefined);
  return (
    <article className={`case ${card.state}`}>
      <div className="case-top">
        <ClassIcon cls={card.class} />
        <div style={{ minWidth: 0 }}>
          <div className="case-title">{humanClass(card.class)}</div>
          <div className="case-claim">{claim}</div>
        </div>
      </div>
      {(card.evidence ?? []).slice(0, maxEvidence).map((ev, i) => (
        <CodeExcerpt key={i} ev={ev} />
      ))}
      {(card.evidence?.length ?? 0) > maxEvidence && <div className="faint small" style={{ marginTop: 8 }}>+{(card.evidence?.length ?? 0) - maxEvidence} more cited {(card.evidence?.length ?? 0) - maxEvidence === 1 ? 'line' : 'lines'}</div>}
      <div className="case-chips">
        <span className={`chip ${st.cls}`}><span className="dot" />{st.label}</span>
        {card.predicted_verdict && <span className="chip">predicts {humanClass(card.predicted_verdict).toLowerCase()}</span>}
        {card.verdict && <span className="chip red">{humanClass(card.verdict)}</span>}
        {seen.length > 0 && <span className="chip green" title={seen.map((x) => `${x.signal}: ${x.detail}`).join('; ')}>{seen.length} signal{seen.length === 1 ? '' : 's'} seen</span>}
        {card.source && <span className="chip" title="where this hypothesis came from">{card.source}</span>}
      </div>
      {card.reason && <div className="faint small" style={{ marginTop: 8 }}>{card.reason}</div>}
      {applied.length > 0 && (
        <div className="case-foot">
          {applied.map((l) => (
            <span key={l.id} className={`lever ${l.applied ? 'ok' : 'no'}`}><i />{l.name.replace(/_/g, ' ')}</span>
          ))}
        </div>
      )}
      {card.runs.length > 0 && (
        <div className="case-foot">
          <span>{card.runs.length} {card.runs.length === 1 ? 'run' : 'runs'}:</span>
          <span className="run-links">
            {card.runs.slice(0, 8).map((r) => (
              <a key={r} href={`#${r}`} onClick={(e) => { e.preventDefault(); onRun?.(r); }}>{shortRun(r, runsMeta?.[r]).replace(/ at .*/, '')}</a>
            ))}
          </span>
        </div>
      )}
    </article>
  );
}
