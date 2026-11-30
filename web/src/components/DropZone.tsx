// DropZone accepts a replay bundle (.json or .json.gz) and validates the
// minimum shape before handing it on. No network involved.
import { useCallback, useRef, useState } from 'react';
import { readBundleFile } from '../lib/gzip';
import { checkBundle } from '../lib/bundle';
import type { ReplayBundle } from '../types/replay';

export function DropZone({ onLoad }: { onLoad: (b: ReplayBundle, name: string) => void }) {
  const [hover, setHover] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const handle = useCallback(
    async (f: File) => {
      setErr(null);
      try {
        const b = checkBundle(await readBundleFile<unknown>(f));
        onLoad(b, f.name);
      } catch (e) {
        setErr((e as Error).message || 'could not read the bundle');
      }
    },
    [onLoad],
  );
  return (
    <div
      className={`dropzone ${hover ? 'hover' : ''}`}
      data-testid="dropzone"
      onDragOver={(e) => { e.preventDefault(); setHover(true); }}
      onDragLeave={() => setHover(false)}
      onDrop={(e) => { e.preventDefault(); setHover(false); const f = e.dataTransfer.files?.[0]; if (f) void handle(f); }}
      onClick={() => inputRef.current?.click()}
      role="button"
      tabIndex={0}
    >
      <input ref={inputRef} data-testid="bundle-input" type="file" accept=".json,.gz,application/json,application/gzip" hidden onChange={(e) => { const f = e.target.files?.[0]; if (f) void handle(f); }} />
      <div className="big">Drop a replay bundle</div>
      <div className="muted small" style={{ marginTop: 6 }}>A .json or .json.gz file exported from Redline. It is read in this tab; nothing is uploaded.</div>
      {err && <div className="error-box" style={{ marginTop: 16, display: 'inline-block' }} role="alert">{err}</div>}
    </div>
  );
}
