// PhaseRail renders the top-of-investigation progress strip.
// Six phases with their state (pending / active / done), elapsed time,
// runs-vs-budget and token / dollar counters. Designed so the parent
// just feeds it the current PhaseEvent plus the static budget cap.

import type { PhaseEvent } from '../lib/sse';
import { formatCount, formatMoney, formatSeconds } from '../lib/format';

export const PHASES = ['Map', 'Suspect', 'Test', 'Trace', 'Fix', 'Verify'] as const;
export type PhaseName = typeof PHASES[number];

export interface PhaseRailProps {
  current: PhaseEvent | null;
  budget: { runs: number; llm_tokens: number; llm_usd: number };
}

export function PhaseRail({ current, budget }: PhaseRailProps) {
  const activeIdx = current ? PHASES.indexOf(current.name as PhaseName) : -1;
  return (
    <div className="phase-rail">
      <div className="phases" role="list" aria-label="investigation phases">
        {PHASES.map((p, i) => {
          const cls = i === activeIdx ? 'active' : activeIdx > i ? 'done' : '';
          return (
            <span key={p} className={`phase ${cls}`.trim()} role="listitem" data-active={i === activeIdx}>
              {p}
            </span>
          );
        })}
      </div>
      <div className="budget">
        <span>
          elapsed <strong>{formatSeconds(current?.elapsed_s ?? 0)}</strong>
        </span>
        <span>
          runs <strong>{current?.runs_used ?? 0} / {budget.runs}</strong>
        </span>
        <span>
          tokens <strong>{formatCount(current?.tokens ?? 0)}</strong>
        </span>
        <span>
          $ <strong>{formatMoney(current?.dollars ?? 0)}</strong>
        </span>
      </div>
    </div>
  );
}
