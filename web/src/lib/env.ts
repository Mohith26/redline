// Build-time switches. STATIC is true in the GitHub Pages build
// (`pnpm build:pages`): no Go server, only the demo packs in /bundles.
// BASE is the URL prefix the app is served under ("/" or "/redline/").

declare const __REDLINE_STATIC__: boolean;

// A compile-time constant (vite `define`), so the bundler drops the server
// code paths from the static build.
export const STATIC: boolean = __REDLINE_STATIC__;

export const BASE: string = (import.meta.env?.BASE_URL as string | undefined) ?? '/';

// asset turns a root path such as "/bundles/index.json" into a URL that
// works under the build's base path.
export function asset(p: string): string {
  if (/^[a-z]+:/i.test(p)) return p;
  return `${BASE.replace(/\/$/, '')}/${p.replace(/^\//, '')}`;
}

// Router basename: "" for "/", "/redline" for "/redline/".
export const ROUTER_BASE: string = BASE.replace(/\/$/, '');

export const REPO_URL = 'https://github.com/Mohith26/redline';
