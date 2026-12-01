import { useEffect, useState } from 'react';
import { Link, Outlet, useLocation } from 'react-router-dom';
import { REPO_URL, STATIC } from './lib/env';

type Theme = 'dark' | 'light';

// The first recorded investigation; the top bar's "Demo" link opens it.
export const DEMO_PACK = 'inv_20261201025720_23895';

function readTheme(): Theme {
  const stored = typeof localStorage !== 'undefined' ? localStorage.getItem('redline-theme') : null;
  if (stored === 'light' || stored === 'dark') return stored;
  return 'dark';
}

export function App() {
  const [theme, setTheme] = useState<Theme>(readTheme);
  const loc = useLocation();
  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
    localStorage.setItem('redline-theme', theme);
  }, [theme]);
  useEffect(() => {
    if (!loc.hash) window.scrollTo(0, 0);
  }, [loc.pathname]); // eslint-disable-line react-hooks/exhaustive-deps
  return (
    <div className="shell">
      <div className="wrap">
        <header className="top">
          <Link to="/" className="status" aria-label="Redline home">
            <i aria-hidden />
            <span>Redline<span className="hide-s">, a durability tester</span></span>
          </Link>
          <nav className="toplinks">
            <Link to={`/demo/${DEMO_PACK}`}>Demo</Link>
            <Link to={{ pathname: '/', hash: '#how' }} className="hide-s">How it works</Link>
            <a href={REPO_URL} title={STATIC ? 'The source repository is private for now' : undefined}>{STATIC ? 'Source (private)' : 'GitHub'}</a>
            <button type="button" onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')} aria-label={`switch to ${theme === 'dark' ? 'light' : 'dark'} theme`}>
              {theme === 'dark' ? 'Light' : 'Dark'}
            </button>
          </nav>
        </header>
      </div>
      <main className="main">
        <Outlet />
      </main>
      <div className="wrap">
        <footer className="foot">
          <span>Redline v0.1.0, an MVP by Mohith Gajjela. Apache-2.0.</span>
          <span className="foot-links">
            <Link to="/replay">Replay a bundle</Link>
            <Link to="/bench">Bench</Link>
            {!STATIC && <a href={`${REPO_URL}#readme`}>README</a>}
            <a href="https://mohithgajjela.com">mohithgajjela.com</a>
          </span>
        </footer>
      </div>
    </div>
  );
}
