// CaseBoard renders the right-hand pane of the live investigation.
// A vertical list of hypothesis cards. Each card has:
//   - a class icon (first letter of the class, inside a rounded square)
//   - a one-line title
//   - a short claim paragraph
//   - a code excerpt (file:line + the quoted line)
//   - a state chip (suspected / testing / confirmed / refuted)
//   - an optional verdict chip (metastable / stable / collapsed)
//
// If a hypothesis has a finding id attached (because its state is
// confirmed), the whole card becomes a Link that routes to the finding
// page. Otherwise it's a plain div.

import { Link } from 'react-router-dom';
import type { Hypothesis } from '../lib/api';

export interface CaseBoardProps {
  hypotheses: Hypothesis[];
  // Optional heading override for pages that reuse the card list.
  heading?: string;
}

export function CaseBoard({ hypotheses, heading = 'case board' }: CaseBoardProps) {
  // Order: confirmed > testing > suspected > refuted. Within a bucket
  // keep the server's order. This surfaces the "news" first.
  const buckets: Record<string, number> = { confirmed: 0, testing: 1, suspected: 2, refuted: 3 };
  const sorted = [...hypotheses].sort((a, b) => (buckets[a.state] ?? 9) - (buckets[b.state] ?? 9));
  return (
    <aside className="board-wrap">
      <h3>{heading}</h3>
      <div className="cards">
        {sorted.length === 0 && <div className="muted">no hypotheses yet</div>}
        {sorted.map((h) => (
          <HypothesisCard key={h.id} h={h} />
        ))}
      </div>
    </aside>
  );
}

function HypothesisCard({ h }: { h: Hypothesis }) {
  const body = (
    <>
      <div className="title">
        <span className={`class-icon icon-${classGroup(h.class)}`} aria-hidden>
          {initial(h.class)}
        </span>
        <span>{h.title}</span>
      </div>
      <div className="claim">{h.claim}</div>
      <div className="excerpt">
        {h.evidence.file}:{h.evidence.line}  {h.evidence.quote}
      </div>
      <div className="chips-row">
        <span className={`chip-small state-${h.state}`}>{h.state}</span>
        {h.verdict && <span className={`chip-small verdict-${h.verdict}`}>{h.verdict}</span>}
        <span className="chip-small class-tag">{h.class}</span>
      </div>
    </>
  );
  if (h.finding) {
    return (
      <Link to={`/finding/${h.finding}`} className="card card-link" aria-label={`open finding ${h.title}`}>
        {body}
      </Link>
    );
  }
  return <div className="card">{body}</div>;
}

// classGroup picks a colour family for the class icon by matching the
// hypothesis class to one of our known fault patterns. Unknown classes
// fall through to "other" which is a neutral grey.
function classGroup(klass: string): string {
  const lower = klass.toLowerCase();
  if (lower.includes('lock')) return 'lock';
  if (lower.includes('retry')) return 'retry';
  if (lower.includes('pool')) return 'pool';
  if (lower.includes('cache') || lower.includes('_stampede_')) return 'cache';
  if (lower.includes('gc')) return 'gc';
  if (lower.includes('timeout')) return 'timeout';
  if (lower.includes('health')) return 'health';
  if (lower.includes('queue')) return 'queue';
  return 'other';
}

function initial(klass: string): string {
  const letters = klass.replace(/[^a-zA-Z]/g, '');
  return letters ? letters[0].toUpperCase() : '?';
}
