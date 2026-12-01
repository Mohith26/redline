/// <reference types="vitest" />
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// Node global; declared here so the config needs no @types/node.
declare const process: { env: Record<string, string | undefined> };

// Two builds:
//   pnpm build        -> ../internal/api/dist, embedded in the Go binary,
//                        served at / with the live API.
//   pnpm build:pages  -> dist-pages/, a fully static site for GitHub Pages
//                        under a sub-path (REDLINE_PAGES_BASE, default
//                        /redline/). No backend: demo packs only.
// The dev server proxies /api to the Go server at :7070.
export default defineConfig(({ mode }) => {
  const pages = mode === 'pages';
  let base = '/';
  if (pages) {
    base = process.env.REDLINE_PAGES_BASE || '/redline/';
    if (!base.startsWith('/')) base = `/${base}`;
    if (!base.endsWith('/')) base = `${base}/`;
  }
  return {
    base,
    plugins: [react()],
    define: {
      __REDLINE_STATIC__: JSON.stringify(pages),
    },
    build: {
      outDir: pages ? 'dist-pages' : '../internal/api/dist',
      emptyOutDir: true,
      sourcemap: false,
    },
    server: {
      port: 5173,
      proxy: {
        '/api': 'http://127.0.0.1:7070',
      },
    },
    test: {
      globals: true,
      environment: 'jsdom',
      setupFiles: ['./src/test-setup.ts'],
    },
  };
});
