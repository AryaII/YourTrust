import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import type { Plugin } from 'vite';
import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';
import { apiOriginProblem, DEFAULT_API_BASE_URL, hostPermissionProblems } from './src/shared/hostPermissions';

/** Fails the build when the panel could not reach its API: the origin must be in host_permissions (CI-C-006 (1)). */
function hostPermissionsCheck(): Plugin {
  let env: Record<string, unknown> = {};
  return {
    name: 'yt-host-permissions',
    apply: 'build',
    configResolved(config) {
      env = config.env; // the same values the app gets as import.meta.env (envDir, mode, process env)
    },
    buildStart() {
      const manifest = JSON.parse(readFileSync(resolve(__dirname, 'public/manifest.json'), 'utf8'));
      const api = (env.VITE_API_BASE_URL as string | undefined) || DEFAULT_API_BASE_URL;
      const problems = hostPermissionProblems(manifest.host_permissions);
      const reach = apiOriginProblem(api, manifest.host_permissions);
      if (reach) problems.push(reach);
      if (problems.length) this.error(problems.join('; '));
    },
  };
}

// Chrome MV3 needs fixed file names: manifest.json (from public/) points at service-worker.js and sidepanel.html,
// and the side panel injects content-script.js by name.
export default defineConfig({
  plugins: [react(), hostPermissionsCheck()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
    chunkSizeWarningLimit: 1500,
    rollupOptions: {
      input: {
        sidepanel: resolve(__dirname, 'sidepanel.html'),
        'service-worker': resolve(__dirname, 'src/background/service-worker.ts'),
        'content-script': resolve(__dirname, 'src/content/content-script.ts'),
      },
      output: {
        entryFileNames: (chunk) => (chunk.name === 'sidepanel' ? 'assets/[name]-[hash].js' : '[name].js'),
        chunkFileNames: 'assets/[name]-[hash].js',
        assetFileNames: 'assets/[name]-[hash][extname]',
      },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['src/test/setup.ts'],
    include: ['src/**/*.test.{ts,tsx}'],
  },
});
