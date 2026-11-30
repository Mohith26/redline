import { render } from '@testing-library/react';
import { describe, it, expect } from 'vitest';

import { DiffViewer } from './DiffViewer';

const DIFF = `--- a/gateway/session.go
+++ b/gateway/session.go
@@
-var sessionsMu sync.Mutex
+var sessionsMu [16]sync.Mutex
 something unchanged`;

describe('DiffViewer', () => {
  it('classifies each line and renders a line number column', () => {
    const { container } = render(<DiffViewer diff={DIFF} />);
    const adds = container.querySelectorAll('.diff-add');
    const dels = container.querySelectorAll('.diff-del');
    const meta = container.querySelectorAll('.diff-meta');
    const hunk = container.querySelectorAll('.diff-hunk');
    expect(adds.length).toBe(1);
    expect(dels.length).toBe(1);
    expect(meta.length).toBe(2);
    expect(hunk.length).toBe(1);
    const ln = container.querySelector('.diff-ln');
    expect(ln?.textContent?.trim()).toBe('1');
  });

  it('truncates at maxLines', () => {
    const big = Array.from({ length: 100 }, (_, i) => ` line ${i}`).join('\n');
    const { container } = render(<DiffViewer diff={big} maxLines={5} />);
    const rows = container.querySelectorAll('.diff-line');
    expect(rows.length).toBe(5);
  });
});
