// DropZone is the drag-drop target on the Replay page. Accepts a
// single .json or .json.gz file and parses it through readBundleFile.
// If the parse succeeds it hands the bundle to onLoad; otherwise it
// shows the error inline.

import { useCallback, useRef, useState } from 'react';
import { readBundleFile } from '../lib/gzip';
import type { ReplayBundle } from '../types/replay';

export interface DropZoneProps {
  onLoad: (b: ReplayBundle) => void;
}

export function DropZone({ onLoad }: DropZoneProps) {
  const [hover, setHover] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [name, setName] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);

  const handleFile = useCallback(
    async (f: File) => {
      setErr(null);
      setName(f.name);
      try {
        const bundle = await readBundleFile<ReplayBundle>(f);
        if (bundle.version !== 1) {
          throw new Error(`unsupported bundle version ${bundle.version}`);
        }
        onLoad(bundle);
      } catch (e) {
        setErr((e as Error).message || 'failed to read bundle');
      }
    },
    [onLoad],
  );

  const onDrop = useCallback(
    (e: React.DragEvent<HTMLDivElement>) => {
      e.preventDefault();
      setHover(false);
      const f = e.dataTransfer.files?.[0];
      if (f) void handleFile(f);
    },
    [handleFile],
  );

  const onPick = useCallback(
    (e: React.ChangeEvent<HTMLInputElement>) => {
      const f = e.target.files?.[0];
      if (f) void handleFile(f);
    },
    [handleFile],
  );

  return (
    <div
      className={`dropzone ${hover ? 'hover' : ''}`.trim()}
      onDragOver={(e) => { e.preventDefault(); setHover(true); }}
      onDragLeave={() => setHover(false)}
      onDrop={onDrop}
      onClick={() => inputRef.current?.click()}
      role="button"
      tabIndex={0}
    >
      <input
        ref={inputRef}
        type="file"
        accept=".json,.gz,application/json,application/gzip"
        onChange={onPick}
        hidden
      />
      <div className="dropzone-icon" aria-hidden>o</div>
      <div className="dropzone-text">
        <strong>drop a replay bundle</strong>
        <div className="muted">.json or .json.gz (gzip detected automatically)</div>
      </div>
      {name && <div className="dropzone-file dim">{name}</div>}
      {err && <div className="dropzone-error">{err}</div>}
    </div>
  );
}
