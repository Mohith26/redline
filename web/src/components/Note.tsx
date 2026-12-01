import { STATIC_NOTE } from '../lib/api';
import { REPO_URL } from '../lib/env';

// StaticNote is shown in the GitHub Pages build wherever a feature needs
// the Go server (live runs, starting an investigation, runs on disk).
export function StaticNote({ what }: { what?: string }) {
  return (
    <p className="static-note" data-testid="static-note">
      {what ? `${what} needs the local server. ` : ''}Runs locally: <code>redline run &lt;target&gt;</code>; see the <a href={`${REPO_URL}#readme`}>README</a>.
    </p>
  );
}

// ErrorNote renders an error message, or the static note when the error
// is the static build saying it has no server.
export function ErrorNote({ msg }: { msg: string }) {
  if (msg === STATIC_NOTE) return <StaticNote what="This page" />;
  return <div className="error-box" role="alert">{msg}</div>;
}
