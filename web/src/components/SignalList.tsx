// SignalList: the mechanism signals a hypothesis named and whether the
// judge saw each one in the data (Section 8.4).

import type { SignalResult } from '../lib/api';

export function SignalList({ claimed, results }: { claimed?: string[]; results?: SignalResult[] }) {
  const byName = new Map((results ?? []).map((r) => [r.signal, r]));
  const names = Array.from(new Set([...(claimed ?? []), ...(results ?? []).map((r) => r.signal)]));
  if (names.length === 0) return <div className="muted small">The hypothesis named no mechanism signals, so the judge had none to check.</div>;
  return (
    <ul className="sig-list" data-testid="signals">
      {names.map((n) => {
        const r = byName.get(n);
        return (
          <li key={n} className={r?.seen ? 'seen' : ''}>
            <b>{n.replace(/_/g, ' ')}</b> {r ? (r.seen ? 'seen in the data' : 'not seen') : 'not evaluated'}
            {r?.detail && <span className="muted">: {r.detail}</span>}
          </li>
        );
      })}
    </ul>
  );
}
