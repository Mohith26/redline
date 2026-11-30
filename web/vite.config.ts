/// <reference types="vitest" />
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// Vite config: build to ../internal/api/dist so the Go binary embeds it
// in one step. Dev server proxies /api to the Go server at :7070 so the
// React app talks to real handlers while iterating.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: '../internal/api/dist',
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
});
