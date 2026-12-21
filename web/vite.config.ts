import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    // `make mock` runs Prism on :4010 from api/openapi.yaml; the dev server forwards API calls to it.
    proxy: {
      '/api': 'http://localhost:4010',
      '/admin/api': 'http://localhost:4010',
    },
  },
  build: {
    outDir: 'dist',
    sourcemap: true,
    chunkSizeWarningLimit: 1500,
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['src/test/setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
    // Node's Request needs an absolute URL; tests mock fetch at this origin.
    env: { VITE_API_BASE_URL: 'http://yt.test' },
  },
});
