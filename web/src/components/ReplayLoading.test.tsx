// Replay loading with no backend: a real gzipped bundle (exported from a
// recorded retrystorm run) is dropped on the DropZone, parsed, validated,
// and rendered by the ReplayPlayer.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { describe, it, expect, vi } from 'vitest';
import { DropZone } from './DropZone';
import { ReplayPlayer } from './ReplayPlayer';
import { checkBundle } from '../lib/bundle';
import type { ReplayBundle } from '../types/replay';

const gz = readFileSync(resolve(__dirname, '../test/fixture.replay.json.gz'));

function fileOf(bytes: Uint8Array, name: string): File {
  const f = new File([bytes], name);
  // jsdom's File may lack arrayBuffer; provide it from the bytes.
  Object.defineProperty(f, 'arrayBuffer', { value: async () => bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) });
  return f;
}

describe('replay loading', () => {
  it('loads a gzipped bundle dropped on the DropZone', async () => {
    const onLoad = vi.fn();
    render(<DropZone onLoad={onLoad} />);
    const input = screen.getByTestId('bundle-input') as HTMLInputElement;
    fireEvent.change(input, { target: { files: [fileOf(new Uint8Array(gz), 'run.replay.json.gz')] } });
    await waitFor(() => expect(onLoad).toHaveBeenCalled());
    const b = onLoad.mock.calls[0][0] as ReplayBundle;
    expect(b.version).toBe(1);
    expect(b.goodput).toHaveLength(60);
    expect(b.topology.edges.map((e) => `${e.from}->${e.to}`).sort()).toEqual(['api->store', 'edge->api', 'gen->edge']);
    // The recorded collapse: goodput 1.0 at t=0, 0 by the end.
    expect(b.goodput[0][1]).toBe(1);
    expect(b.goodput[59][1]).toBe(0);
  });

  it('loads a plain JSON bundle too', async () => {
    const onLoad = vi.fn();
    render(<DropZone onLoad={onLoad} />);
    const json = new TextEncoder().encode(JSON.stringify({ version: 1, run_id: 'x', topology: { nodes: [], edges: [] }, tick_hz: 1, frames: [], goodput: [], events: [] }));
    fireEvent.change(screen.getByTestId('bundle-input'), { target: { files: [fileOf(json, 'x.json')] } });
    await waitFor(() => expect(onLoad).toHaveBeenCalled());
  });

  it('shows a readable error for a bad file', async () => {
    const onLoad = vi.fn();
    render(<DropZone onLoad={onLoad} />);
    fireEvent.change(screen.getByTestId('bundle-input'), { target: { files: [fileOf(new TextEncoder().encode('{"version":2}'), 'bad.json')] } });
    expect(await screen.findByRole('alert')).toHaveTextContent('unsupported bundle version 2');
    expect(onLoad).not.toHaveBeenCalled();
  });

  it('renders the player with measured readouts and the load note', async () => {
    const { gunzipSync } = await import('node:zlib');
    const b = checkBundle(JSON.parse(gunzipSync(gz).toString('utf8')));
    render(<ReplayPlayer bundle={b} autoplay={false} />);
    expect(screen.getByTestId('topology-canvas')).toBeInTheDocument();
    expect(screen.getByText(/load was held constant/)).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: /Trigger bands/ })).toHaveAttribute('aria-checked', 'true');
  });
});
