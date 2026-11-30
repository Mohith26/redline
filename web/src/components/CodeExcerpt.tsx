import type { Evidence } from '../lib/api';

export function CodeExcerpt({ ev }: { ev: Evidence }) {
  const ex = ev.excerpt;
  return (
    <div className="code-block">
      <div className="code-head">
        <span>
          <span className="path">{ev.file}</span>
          <span className="faint">:{ev.line}</span>
        </span>
        {ex && ex.source !== 'worktree' && <span className="faint">{ex.source}</span>}
        {ex && !ex.quote_matches && <span style={{ color: 'var(--red-ink)' }}>quote not found at this line</span>}
      </div>
      <div className="code-body code">
        {ex ? (
          ex.lines.map((l, i) => {
            const n = ex.start_line + i;
            return (
              <div key={n} className={`code-line ${n === ev.line ? 'hl' : ''}`}>
                <span className="ln">{n}</span>
                <span>{l.replace(/\t/g, '    ')}</span>
              </div>
            );
          })
        ) : (
          <div className="code-line hl">
            <span className="ln">{ev.line}</span>
            <span>{ev.quote}</span>
          </div>
        )}
      </div>
    </div>
  );
}
