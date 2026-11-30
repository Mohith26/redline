import { useNavigate } from 'react-router-dom';
import { useState } from 'react';

// Start page: single input, three example chips, and
// "Watch a recorded investigation". No pasted link actually triggers
// an investigation yet (the orchestrator stub is W0/W5's work); the
// three chips route to a pre-recorded demo investigation.
export function StartPage() {
  const nav = useNavigate();
  const [link, setLink] = useState('');

  const open = (target: string) => {
    // All example chips point at the single demo investigation today.
    nav(`/investigation/demo?target=${encodeURIComponent(target)}`);
  };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    if (!link.trim()) return;
    open(link.trim());
  };

  return (
    <div className="narrow start-hero">
      <h1>Find what makes it collapse, then what keeps it there.</h1>
      <p className="sub">
        Paste a GitHub repo, image, or compose file. Redline will build it, drive it, and
        hunt for the conditions that take it down and keep it down.
      </p>
      <form className="start-input" onSubmit={submit}>
        <input
          type="text"
          placeholder="github.com/you/your-service, an image, or path/to/compose.yaml"
          value={link}
          onChange={(e) => setLink(e.target.value)}
          aria-label="paste a link"
        />
        <button type="submit" className="primary">
          start
        </button>
      </form>
      <div className="chips">
        <button type="button" className="chip" onClick={() => open('bench/targets/mailgate')}>
          mailgate
        </button>
        <button
          type="button"
          className="chip"
          onClick={() => open('bench/targets/retrystorm')}
        >
          retrystorm
        </button>
        <button
          type="button"
          className="chip"
          onClick={() => open('bench/targets/stampede')}
        >
          stampede
        </button>
      </div>
      <div className="watch">
        <button type="button" className="button" onClick={() => nav('/replay/demo')}>
          watch a recorded investigation
        </button>
      </div>
    </div>
  );
}
