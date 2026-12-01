import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, it, expect, vi, afterEach } from 'vitest';
import { StartPage } from './StartPage';

afterEach(() => vi.unstubAllGlobals());

describe('StartPage', () => {
  it('renders the landing copy and one card per recorded investigation', async () => {
    const index = {
      samples: [
        { pack: 'inv_20261201025720_23895', file: 'inv_20261201025720_23895/003-trigger.replay.json.gz', run: '003-trigger', target: 'timeoutcascade', status: 'CONFIRMED', title: 't', detail: 'd', full_chain: true, fix: 'accepted', values: { trials: 35 } },
      ],
    };
    vi.stubGlobal('fetch', vi.fn(async (url: string) => (String(url).endsWith('index.json') ? new Response(JSON.stringify(index)) : new Response('', { status: 404 }))));
    render(
      <MemoryRouter>
        <StartPage />
      </MemoryRouter>,
    );
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('Redline');
    expect(screen.getByText('How it works', { selector: 'h2' })).toBeInTheDocument();
    expect(screen.getByText('What v0.1.0 does not do yet')).toBeInTheDocument();
    await waitFor(() => expect(screen.getAllByTestId('demo-card')).toHaveLength(1));
    expect(screen.getByTestId('demo-card')).toHaveTextContent('removes a capacity cap');
    expect(screen.getByTestId('demo-card')).toHaveTextContent('35 trials');
  });
});
