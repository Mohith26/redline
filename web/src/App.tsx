import { useEffect, useState } from 'react';
import { Link, NavLink, Outlet } from 'react-router-dom';

type Theme = 'dark' | 'light';

function readTheme(): Theme {
  const stored = localStorage.getItem('redline-theme');
  if (stored === 'light' || stored === 'dark') return stored;
  return 'dark';
}

export function App() {
  const [theme, setTheme] = useState<Theme>(readTheme);

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
    localStorage.setItem('redline-theme', theme);
  }, [theme]);

  return (
    <div className="app">
      <header className="topbar">
        <Link to="/" className="brand">
          <span className="dot" aria-hidden />
          redline
        </Link>
        <nav>
          <NavLink to="/" end className={({ isActive }) => (isActive ? 'active' : '')}>
            start
          </NavLink>
          <NavLink to="/bench" className={({ isActive }) => (isActive ? 'active' : '')}>
            bench
          </NavLink>
          <NavLink
            to="/replay/demo"
            className={({ isActive }) => (isActive ? 'active' : '')}
          >
            replay
          </NavLink>
        </nav>
        <div className="spacer" />
        <button
          type="button"
          className="theme-toggle"
          onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}
          aria-label="toggle theme"
        >
          {theme === 'dark' ? 'light' : 'dark'} theme
        </button>
      </header>
      <main className="main">
        <Outlet />
      </main>
    </div>
  );
}
