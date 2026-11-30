// Toast is a tiny ephemeral banner that appears top-right. Used for
// non-fatal errors (SSE reconnect, gzip decode warning) so a page doesn't
// have to wire its own error state for every transient event.
//
// Deliberately minimal: no queue, no animation library. If the parent
// wants to stack multiple toasts it renders multiple Toast nodes.

import { useEffect } from 'react';

export interface ToastProps {
  kind?: 'info' | 'warn' | 'error';
  message: string;
  // Milliseconds before auto-dismissing. 0 = no auto-dismiss.
  timeout?: number;
  onDismiss?: () => void;
}

export function Toast({ kind = 'info', message, timeout = 4000, onDismiss }: ToastProps) {
  useEffect(() => {
    if (!onDismiss || !timeout) return;
    const id = setTimeout(onDismiss, timeout);
    return () => clearTimeout(id);
  }, [timeout, onDismiss]);

  return (
    <div className={`toast toast-${kind}`} role="status" aria-live="polite">
      <span className="toast-text">{message}</span>
      {onDismiss && (
        <button type="button" className="toast-dismiss" onClick={onDismiss} aria-label="dismiss">
          x
        </button>
      )}
    </div>
  );
}
