import { defineConfig } from 'vitest/config';
import { loadEnv } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig(({ mode }) => {
  // Where `npm run dev` forwards /api and /admin/api. Default: Prism from `make mock` on :4010. Set
  // VITE_PROXY_TARGET (shell or web/.env.local) to point the dev server at a real backend instead.
  const env = loadEnv(mode, process.cwd(), 'VITE_');
  const proxyTarget = env.VITE_PROXY_TARGET || 'http://localhost:4010';

  return {
    plugins: [react()],
    server: {
      port: 5173,
      proxy: {
        '/api': proxyTarget,
        '/admin/api': proxyTarget,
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
      // Heavy full-page tests (whole app + Ant Design under jsdom) need more than 5 s on a 2-core CI runner.
      testTimeout: 20000,
      hookTimeout: 20000,
      setupFiles: ['src/test/setup.ts'],
      include: ['src/**/*.test.{ts,tsx}'],
      // Node's Request needs an absolute URL; tests mock fetch at this origin.
      env: { VITE_API_BASE_URL: 'http://yt.test' },
    },
  };
});
