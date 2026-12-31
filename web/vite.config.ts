import { defineConfig } from 'vitest/config';
import { loadEnv } from 'vite';
import react from '@vitejs/plugin-react';
import { devProxy } from './src/devProxy';

export default defineConfig(({ mode }) => {
  // Where `npm run dev` forwards /api, /admin/api and /mock-gateway/: see src/devProxy.ts.
  const env = loadEnv(mode, process.cwd(), 'VITE_');

  return {
    plugins: [react()],
    server: {
      port: 5173,
      proxy: devProxy(env.VITE_PROXY_TARGET),
    },
    build: {
      outDir: 'dist',
      sourcemap: true,
      chunkSizeWarningLimit: 1500,
    },
    test: {
      environment: 'jsdom',
      globals: true,
      // Heavy full-page tests (whole app + Ant Design under jsdom) need more than 5 s on a 2-core CI runner.
      testTimeout: 20000,
      hookTimeout: 20000,
      setupFiles: ['src/test/setup.ts'],
      include: ['src/**/*.test.{ts,tsx}', 'screens/**/*.test.{ts,tsx}', 'e2e/**/*.test.ts'],
      // Node's Request needs an absolute URL; tests mock fetch at this origin.
      env: { VITE_API_BASE_URL: 'http://yt.test' },
    },
  };
});
