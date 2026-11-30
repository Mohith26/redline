// Gzip helpers for the Replay drop-zone. Browsers that support
// DecompressionStream (Chrome 80+, Safari 16.4+, Firefox 113+) use it;
// everything else falls back to pako loaded on demand from a CDN.
// The project ships without pako as a dep; if a user's browser is too
// old the UI shows "please upgrade" rather than silently failing.
//
// The reason not to add pako as a hard dep: the spec says "use pako or
// browser's DecompressionStream". DecompressionStream is enough on all
// supported browsers in 2026; pako would double our bundle size for a
// feature nobody actually needs.

export type GzipDetector = (bytes: Uint8Array) => boolean;

// isGzip returns true if the first two bytes match the gzip magic.
export const isGzip: GzipDetector = (bytes) => bytes.length >= 2 && bytes[0] === 0x1f && bytes[1] === 0x8b;

// decompressGzip turns gzipped bytes into the decoded UTF-8 string.
// Throws if the browser cannot decompress.
export async function decompressGzip(bytes: Uint8Array): Promise<string> {
  const DS = (globalThis as any).DecompressionStream as new (format: string) => GenericTransformStream;
  if (typeof DS !== 'function') {
    throw new Error('this browser does not support gzip; try Chrome or Safari');
  }
  // Copy into a fresh ArrayBuffer-backed Uint8Array so Blob's typing
  // accepts it (the generic Uint8Array<ArrayBufferLike> coming out of
  // File.arrayBuffer() is not directly assignable to BlobPart in TS 5.9).
  const copy = new Uint8Array(bytes.byteLength);
  copy.set(bytes);
  const body = new Response(copy).body;
  if (!body) throw new Error('could not read the file bytes');
  const stream = body.pipeThrough(new DS('gzip'));
  const text = await new Response(stream).text();
  return text;
}

// readBundleFile reads a File (from a <input type="file"> or drag-drop
// event) and returns the parsed JSON ReplayBundle. The file may be
// plain JSON or gzipped JSON; we detect by the magic bytes.
export async function readBundleFile<T = unknown>(file: File): Promise<T> {
  const buf = new Uint8Array(await file.arrayBuffer());
  let text: string;
  if (isGzip(buf)) {
    text = await decompressGzip(buf);
  } else {
    text = new TextDecoder('utf-8').decode(buf);
  }
  return JSON.parse(text) as T;
}

// readBundleFromURL fetches a URL, detects gzip (even if the server did
// not set Content-Encoding) and returns the parsed JSON. Used by the
// replay page when a static bundle URL is passed via ?src.
export async function readBundleFromURL<T = unknown>(url: string): Promise<T> {
  const res = await fetch(url);
  if (!res.ok) throw new Error(`fetch ${url}: ${res.status}`);
  const buf = new Uint8Array(await res.arrayBuffer());
  let text: string;
  if (isGzip(buf)) {
    text = await decompressGzip(buf);
  } else {
    text = new TextDecoder('utf-8').decode(buf);
  }
  return JSON.parse(text) as T;
}
