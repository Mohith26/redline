// PhaseRail: Map, Suspect, Test, Trace, Fix, Verify with the recorded
// elapsed time of each step. Prep steps (intake, build, fleet, baseline)
// are folded into "Map" so the rail matches Section 17.2.

import type { PhaseSpan } from '../lib/api';
import { fmtDuration } from '../lib/format';

const RAIL: { name: string; steps: string[] }[] = [
  { name: 'Map', steps: ['INTAKE', 'BUILD', 'FLEET_UP', 'BASELINE', 'MAP'] },
  { name: 'Suspect', steps: ['SUSPECT', 'PLAN'] },
  { name: 'Test', steps: ['TEST'] },
  { name: 'Trace', steps: ['TRACE'] },
  { name: 'Fix', steps: ['FIX'] },
  { name: 'Verify', steps: ['VERIFY', 'REPORT'] },
];

export function railState(phases: PhaseSpan[], name: string, now?: number): { state: 'pending' | 'active' | 'done'; dur?: number } {
  const def = RAIL.find((r) => r.name === name)!;
  const spans = phases.filter((p) => def.steps.includes(p.name) && p.start);
  if (spans.length === 0) return { state: 'pending' };
  const allDone = def.steps.every((s) => {
    const sp = phases.find((p) => p.name === s);
    return sp ? !!sp.end : name === 'Verify' && s === 'REPORT' ? false : true;
  });
  const start = Math.min(...spans.map((s) => s.start_s));
  const anyOpen = spans.some((s) => !s.end);
  const end = Math.max(...spans.map((s) => (s.end ? s.end_s ?? s.start_s : now ?? s.start_s)));
  return { state: anyOpen || !allDone ? 'active' : 'done', dur: end - start };
}

export function PhaseRail({ phases, now }: { phases: PhaseSpan[]; now?: number }) {
  return (
    <div className="rail" role="list" aria-label="investigation phases">
      {RAIL.map((r) => {
        const s = railState(phases, r.name, now);
        return (
          <div key={r.name} role="listitem" className={`rail-step ${s.state}`}>
            <div className="nm">{r.name}</div>
            <div className="tm num">{s.state === 'pending' ? 'waiting' : s.dur != null ? fmtDuration(s.dur) : ''}</div>
            <div className="bar" />
          </div>
        );
      })}
    </div>
  );
}
