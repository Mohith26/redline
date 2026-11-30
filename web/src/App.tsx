import { useEffect, useState } from 'react';
import { Link, NavLink, Outlet } from 'react-router-dom';

type Theme = 'dark' | 'light';

function readTheme(): Theme {
  const stored = typeof localStorage !== 'undefined' ? localStorage.getItem('redline-theme') : null;
  if (stored === 'light' || stored === 'dark') return stored;
  return 'dark';
}

export function App() {
  const [theme, setTheme] = useState<Theme>(readTheme);
  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
    localStorage.setItem('redline-theme', theme);
  }, [theme]);
  const cls = ({ isActive }: { isActive: boolean }) => (isActive ? 'active' : '');
  return (
    <div className="shell">
      <header className="topbar">
        <Link to="/" className="brand" aria-label="Redline home">
          <span className="brand-mark" aria-hidden />
          Redline
        </Link>
        <nav className="nav">
          <NavLink to="/" end className={cls}>Start</NavLink>
          <NavLink to="/bench" className={cls}>Bench</NavLink>
          <NavLink to="/replay" className={cls}>Replay</NavLink>
        </nav>
        <div className="spacer" />
        <button type="button" className="icon-btn" onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')} aria-label={`switch to ${theme === 'dark' ? 'light' : 'dark'} theme`}>
          {theme === 'dark' ? (
            <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round"><circle cx="8" cy="8" r="3" /><path d="M8 1.5v1.5M8 13v1.5M1.5 8H3M13 8h1.5M3.4 3.4l1 1M11.6 11.6l1 1M3.4 12.6l1-1M11.6 4.4l1-1" /></svg>
          ) : (
            <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round"><path d="M13.5 9.5A6 6 0 016.5 2.5a6 6 0 107 7z" /></svg>
          )}
        </button>
      </header>
      <main className="main">
        <Outlet />
      </main>
    </div>
  );
}
