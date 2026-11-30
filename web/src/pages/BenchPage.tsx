import { useNavigate } from 'react-router-dom';

// BenchPage renders a dot plot: target x method, each dot is one seed.
// Clicking a dot would open its run; for now it routes to the demo
// finding page since real bench runs are W5's work.
const TARGETS = [
  'mailgate',
  'retrystorm',
  'stampede',
  'poolhog',
  'unboundq',
  'sinkhole',
  'coldstart',
  'timeoutcascade',
  'gcspiral',
  'liarhealth',
  'fanout',
  'herdlock',
];
const METHODS = ['M0 random', 'M1 sweep', 'M2 single', 'M3 team'] as const;

// Each cell is three dots (seeds); true = found.
// Pattern: teams and sweeps do well on most, random struggles.
function rowFor(target: string): boolean[][] {
  const hash = Array.from(target).reduce((a, c) => a + c.charCodeAt(0), 0);
  return METHODS.map((_, m) => {
    return [0, 1, 2].map((s) => {
      // Rough: M3 almost always, M1 often, M2 sometimes, M0 rarely.
      const r = ((hash + s * 7 + m * 13) * 2654435761) >>> 0;
      const pct = r / 0xffffffff;
      const threshold = [0.3, 0.72, 0.6, 0.9][m];
      return pct < threshold;
    });
  });
}

export function BenchPage() {
  const nav = useNavigate();
  return (
    <div className="wide">
      <h1 style={{ fontSize: 22, fontWeight: 500, margin: '0 0 8px' }}>bench</h1>
      <p className="muted" style={{ marginTop: 0, marginBottom: 24 }}>
        One dot per seed. Green means the planted bug was confirmed. Numbers here are a
        stub until S1 runs; see results/S1.json when it exists.
      </p>
      <div className="dotplot">
        <div></div>
        {METHODS.map((m) => (
          <div key={m} className="header">
            {m}
          </div>
        ))}
        {TARGETS.map((t) => {
          const row = rowFor(t);
          return (
            <div key={t} style={{ display: 'contents' }}>
              <div className="row-label">{t}</div>
              {row.map((cell, i) => (
                <div key={i} className="cell">
                  {cell.map((found, s) => (
                    <span
                      key={s}
                      className={`dot ${found ? 'found' : 'missed'}`}
                      title={`${t} / ${METHODS[i]} / seed ${s + 1}`}
                      onClick={() => nav('/finding/demo')}
                    />
                  ))}
                </div>
              ))}
            </div>
          );
        })}
      </div>
    </div>
  );
}
