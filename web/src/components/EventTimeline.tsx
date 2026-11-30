// EventTimeline renders the list of ReplayEvents under the goodput
// line on the Finding page. Each row has an icon by kind, the event
// label, the trigger time and (if applicable) the band duration.
// Rows are clickable; the parent is called with the event's t so the
// scrubber can jump there.

import type { ReplayEvent } from '../types/replay';

export interface EventTimelineProps {
  events: ReplayEvent[];
  currentT?: number;
  onPick?: (t: number) => void;
}

export function EventTimeline({ events, currentT, onPick }: EventTimelineProps) {
  if (events.length === 0) {
    return <div className="muted">no events</div>;
  }
  // Keep source order; the server already sorts by t.
  return (
    <ul className="event-timeline" role="list">
      {events.map((e, i) => {
        const active = currentT != null && currentT >= e.t && (e.band_end_t == null || currentT <= e.band_end_t);
        const dur = e.band_end_t != null ? e.band_end_t - e.t : null;
        return (
          <li key={`${e.t}-${e.kind}-${i}`} className={`event-row ${active ? 'active' : ''}`.trim()}>
            <button
              type="button"
              className="event-pick"
              onClick={() => onPick?.(e.t)}
              aria-label={`jump to ${e.label || e.kind} at ${e.t.toFixed(1)}s`}
            >
              <span className={`event-glyph kind-${slug(e.kind)}`}>{glyphFor(e.kind)}</span>
              <span className="event-label">{e.label || e.kind}</span>
              <span className="event-time dim">t={e.t.toFixed(1)}s</span>
              {dur != null && <span className="event-dur dim">+{dur.toFixed(0)}s</span>}
            </button>
          </li>
        );
      })}
    </ul>
  );
}

function glyphFor(kind: string): string {
  const k = kind.toLowerCase();
  if (k.includes('flush')) return 'F';
  if (k.includes('trigger_on')) return '>';
  if (k.includes('trigger_off')) return '<';
  if (k.includes('kill')) return 'K';
  if (k.includes('restart')) return 'R';
  if (k.includes('burst')) return 'B';
  if (k.includes('partition')) return 'P';
  return '.';
}

function slug(s: string): string {
  return s.toLowerCase().replace(/[^a-z0-9]+/g, '_');
}
