// Unified diff viewer for fix.patch.
export function DiffView({ patch }: { patch: string }) {
  const files: { name: string; lines: string[] }[] = [];
  const all = patch.split('\n');
  for (let i = 0; i < all.length; i++) {
    const l = all[i];
    if (l.startsWith('diff --git ')) {
      const m = / b\/(.+)$/.exec(l);
      files.push({ name: m ? m[1] : l, lines: [] });
    } else if (l.startsWith('--- ') && all[i + 1]?.startsWith('+++ ')) {
      // File header of a plain unified diff (no "diff --git" line).
      const name = all[i + 1].slice(4).replace(/^b\//, '').replace(/\t.*$/, '');
      const last = files[files.length - 1];
      if (!last || last.lines.length > 0) files.push({ name, lines: [] });
      i++;
    } else if (l.startsWith('index ')) {
      continue;
    } else if (files.length) {
      files[files.length - 1].lines.push(l);
    }
  }
  if (files.length === 0) files.push({ name: 'patch', lines: patch.split('\n') });
  return (
    <div>
      {files.map((f) => {
        const adds = f.lines.filter((l) => l.startsWith('+')).length;
        const dels = f.lines.filter((l) => l.startsWith('-')).length;
        return (
          <div className="code-block" key={f.name} data-testid="diff-file">
            <div className="code-head">
              <span className="path">{f.name}</span>
              <span>
                <span style={{ color: 'var(--green)' }}>+{adds}</span> <span style={{ color: 'var(--red-ink)' }}>-{dels}</span>
              </span>
            </div>
            <div className="code-body code">
              {f.lines.filter((l, i, a) => !(i === a.length - 1 && l === '')).map((l, i) => (
                <div key={i} className={`code-line ${l.startsWith('+') ? 'add' : l.startsWith('-') ? 'del' : l.startsWith('@@') ? 'hunk' : ''}`}>
                  <span className="ln">{l.startsWith('+') ? '+' : l.startsWith('-') ? '-' : ''}</span>
                  <span>{(l.startsWith('+') || l.startsWith('-') || l.startsWith(' ') ? l.slice(1) : l).replace(/\t/g, '    ')}</span>
                </div>
              ))}
            </div>
          </div>
        );
      })}
    </div>
  );
}
