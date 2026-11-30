import { render, screen } from '@testing-library/react';
import { describe, it, expect } from 'vitest';

import { BeforeAfter } from './BeforeAfter';

describe('BeforeAfter', () => {
  it('renders a row for the union of keys', () => {
    render(
      <BeforeAfter
        before={{ goodput: 0.4, p99_ms: 800 }}
        after={{ goodput: 0.99, p99_ms: 250, retry_rate: 0.01 }}
      />,
    );
    expect(screen.getByText(/goodput/)).toBeInTheDocument();
    expect(screen.getByText(/p99 \(ms\)/)).toBeInTheDocument();
    expect(screen.getByText(/retry rate/)).toBeInTheDocument();
  });

  it('marks goodput improvement as a good delta', () => {
    const { container } = render(
      <BeforeAfter before={{ goodput: 0.4 }} after={{ goodput: 0.99 }} />,
    );
    const good = container.querySelector('.delta-good');
    expect(good).toBeTruthy();
    expect(good?.textContent).toContain('+');
  });

  it('marks p99 improvement (lower) as a good delta', () => {
    const { container } = render(
      <BeforeAfter before={{ p99_ms: 800 }} after={{ p99_ms: 200 }} />,
    );
    const good = container.querySelector('.delta-good');
    expect(good).toBeTruthy();
    expect(good?.textContent).toContain('-');
  });
});
