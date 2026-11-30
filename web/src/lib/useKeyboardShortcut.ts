// useKeyboardShortcut attaches a document-level keydown listener for
// one or more keys and calls the handler. It ignores events coming
// from inputs / textareas so the Replay scrubber's space-to-pause
// shortcut doesn't swallow the user's typing on the start page.
//
// The Replay and Finding pages both use this to wire 'space' -> toggle
// playback and arrow keys -> step frame.

import { useEffect } from 'react';

export interface ShortcutMap {
  [key: string]: (e: KeyboardEvent) => void;
}

export function useKeyboardShortcut(map: ShortcutMap, enabled = true) {
  useEffect(() => {
    if (!enabled) return;
    const handler = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null;
      if (target && (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA' || target.isContentEditable)) {
        return;
      }
      const key = normaliseKey(e);
      const fn = map[key];
      if (fn) {
        fn(e);
      }
    };
    document.addEventListener('keydown', handler);
    return () => document.removeEventListener('keydown', handler);
    // We intentionally re-subscribe when enabled flips, but not when the
    // map object identity changes, so callers can pass inline objects.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled]);
}

function normaliseKey(e: KeyboardEvent): string {
  if (e.key === ' ') return 'space';
  if (e.key === 'ArrowLeft') return 'left';
  if (e.key === 'ArrowRight') return 'right';
  if (e.key === 'ArrowUp') return 'up';
  if (e.key === 'ArrowDown') return 'down';
  if (e.key === 'Escape') return 'esc';
  return e.key.toLowerCase();
}
