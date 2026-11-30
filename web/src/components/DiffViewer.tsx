// DiffViewer renders a unified diff with line-level colouring. The
// upstream patch source is `finding.fix.diff` which is already in
// unified format; we just split and classify each line.
//
// Design call: no external diff library. The diff we display is always
// the small patch the FIX agent emits (think "a handful of lines"),
// not a full file diff. A classifier that cares only about leading
// character per line is enough.

export interface DiffViewerProps {
  diff: string;
  // Max lines to show inline; longer diffs are truncated with a
  // "show all" pseudo-button (the parent chooses whether to wire it).
  maxLines?: number;
}

type DiffLineKind = 'meta' | 'hunk' | 'add' | 'del' | 'ctx';

interface DiffLine {
  kind: DiffLineKind;
  text: string;
  lineNo: number;
}

export function DiffViewer({ diff, maxLines = 400 }: DiffViewerProps) {
  const lines = classify(diff).slice(0, maxLines);
  return (
    <pre className="diff-view" aria-label="unified diff">
      {lines.map((l) => (
        <div key={l.lineNo} className={`diff-line diff-${l.kind}`}>
          <span className="diff-ln" aria-hidden>
            {l.lineNo.toString().padStart(3, ' ')}
          </span>
          <span className="diff-text">{l.text}</span>
        </div>
      ))}
    </pre>
  );
}

function classify(diff: string): DiffLine[] {
  const rows = diff.split(/\r?\n/);
  const out: DiffLine[] = [];
  rows.forEach((text, i) => {
    let kind: DiffLineKind = 'ctx';
    if (text.startsWith('@@')) kind = 'hunk';
    else if (text.startsWith('+++') || text.startsWith('---') || text.startsWith('diff ') || text.startsWith('index ')) kind = 'meta';
    else if (text.startsWith('+')) kind = 'add';
    else if (text.startsWith('-')) kind = 'del';
    out.push({ kind, text, lineNo: i + 1 });
  });
  return out;
}
