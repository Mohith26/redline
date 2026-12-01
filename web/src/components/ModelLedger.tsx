// ModelLedger: every agent call the engine recorded, with tokens and wall
// time, and the run totals. Copied from llm_calls.json.

import type { RunLedger } from '../lib/api';
import { fmtMs, fmtTokens } from '../lib/format';

export function ModelLedger({ ledger }: { ledger?: RunLedger }) {
  const calls = ledger?.llm_calls ?? [];
  const tot = ledger?.llm_totals;
  if (!ledger) return <div className="empty">No model ledger was recorded.</div>;
  return (
    <div className="card ledger" style={{ padding: 18 }} data-testid="model-ledger">
      <div style={{ display: 'flex', justifyContent: 'space-between', gap: 12, alignItems: 'baseline', flexWrap: 'wrap' }}>
        <div style={{ fontWeight: 600 }}>Agent calls</div>
        <div className="muted small">
          method {ledger.method ?? 'n/a'}
          {ledger.llm && ledger.llm !== 'none' ? `, ${ledger.llm} ${ledger.model ?? ''}` : ', no model'}
        </div>
      </div>
      {tot && (
        <div className="ledger-tot num">
          <span><b>{fmtTokens(tot.calls)}</b> calls</span>
          <span><b>{fmtTokens(tot.total_tokens)}</b> tokens</span>
          <span><b>{fmtMs(tot.wall_ms)}</b> model wall time</span>
          <span><b>${tot.usd.toFixed(2)}</b> spend</span>
        </div>
      )}
      {calls.length === 0 ? (
        <div className="muted small" style={{ marginTop: 8 }}>
          {ledger.method === 'sweep' || ledger.method === 'random' ? 'This method samples the lever space without a model, so there are no agent calls.' : 'No agent calls were recorded.'}
        </div>
      ) : (
        <table className="ba-table" style={{ marginTop: 10 }}>
          <thead>
            <tr><th>Role</th><th className="r">Prompt</th><th className="r">Output</th><th className="r">Wall</th><th /></tr>
          </thead>
          <tbody>
            {calls.map((c) => (
              <tr key={c.seq}>
                <td>{c.role.replace(/^suspect\./, 'suspect ').replace(/_/g, ' ')}<div className="faint small">{c.model}{c.provider.startsWith('cassette') ? ', recorded cassette' : ''}</div></td>
                <td className="r num">{fmtTokens(c.prompt_tokens)}</td>
                <td className="r num">{fmtTokens(c.completion_tokens)}</td>
                <td className="r num">{fmtMs(c.wall_ms)}</td>
                <td className="r">{c.ok ? '' : <span className="chip red" title={c.error}>failed</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </div>
  );
}
