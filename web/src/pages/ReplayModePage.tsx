// Replay mode works with no backend: it reads a bundle from a dropped
// file or from a static URL (?src=). Samples are static files shipped in
// the build under /bundles/, produced from recorded runs.

import { useEffect, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import type { ReplayBundle } from '../types/replay';
import { DropZone } from '../components/DropZone';
import { ReplayPlayer } from '../components/ReplayPlayer';
import { readBundleFromURL } from '../lib/gzip';
import { checkBundle } from '../lib/bundle';

interface Sample {
  file: string;
  title: string;
  detail: string;
}

export function ReplayModePage() {
  const [params, setParams] = useSearchParams();
  const src = params.get('src');
  const [bundle, setBundle] = useState<ReplayBundle | null>(null);
  const [name, setName] = useState<string>('');
  const [err, setErr] = useState<string | null>(null);
  const [samples, setSamples] = useState<Sample[]>([]);

  useEffect(() => {
    fetch('/bundles/index.json')
      .then((r) => (r.ok ? r.json() : { samples: [] }))
      .then((j) => setSamples(j.samples ?? []))
      .catch(() => setSamples([]));
  }, []);

  useEffect(() => {
    if (!src) return;
    setErr(null);
    readBundleFromURL<unknown>(src)
      .then((b) => {
        setBundle(checkBundle(b));
        setName(src.split('/').pop() ?? src);
      })
      .catch((e) => setErr((e as Error).message));
  }, [src]);

  return (
    <div className="page">
      <div className="inv-head">
        <div>
          <h1 className="h-headline">Replay</h1>
          <p className="muted" style={{ margin: '6px 0 0', maxWidth: 680 }}>
            Open a recorded run from a bundle file. Everything happens in this tab, so a bundle can be shown anywhere the static build is served.
          </p>
        </div>
        {bundle && (
          <button type="button" className="btn" onClick={() => { setBundle(null); setParams({}); }}>
            Open another
          </button>
        )}
      </div>
      {err && <div className="error-box" role="alert" style={{ marginBottom: 16 }}>{err}</div>}
      {bundle ? (
        <>
          <ReplayPlayer
            bundle={bundle}
            title={<span className="small muted"><b style={{ color: 'var(--text)' }}>{bundle.run_id}</b> · {bundle.frames.length} s recorded · {name}</span>}
          />
        </>
      ) : (
        <>
          <DropZone onLoad={(b, n) => { setBundle(b); setName(n); }} />
          {samples.length > 0 && (
            <>
              <div className="eyebrow" style={{ marginTop: 32 }}>Bundles shipped with this build</div>
              <div className="samples">
                {samples.map((s) => (
                  <button key={s.file} type="button" className="sample" onClick={() => setParams({ src: `/bundles/${s.file}` })}>
                    <div style={{ fontWeight: 600 }}>{s.title}</div>
                    <div className="muted small" style={{ marginTop: 4 }}>{s.detail}</div>
                  </button>
                ))}
              </div>
            </>
          )}
        </>
      )}
    </div>
  );
}
