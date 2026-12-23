import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import { apiOriginProblem, DEFAULT_API_BASE_URL, hostPermissionProblems } from './hostPermissions';

const manifest = JSON.parse(readFileSync(resolve(__dirname, '../../public/manifest.json'), 'utf8')) as {
  permissions: string[];
  host_permissions?: unknown;
  content_scripts?: unknown;
  optional_host_permissions?: unknown;
};

describe('FR-PL-1 the panel reaches the API through host_permissions, not CORS (CI-C-006 (1))', () => {
  it('the manifest grants the dev API origin and nothing else; the other permissions are unchanged', () => {
    expect(manifest.host_permissions).toEqual(['https://localhost:8443/*']);
    expect(hostPermissionProblems(manifest.host_permissions)).toEqual([]);
    expect(manifest.permissions).toEqual(['sidePanel', 'activeTab', 'scripting', 'storage']);
    // Pages are still read only on the user's action (activeTab), never through a declared content script.
    expect(manifest.content_scripts).toBeUndefined();
    expect(manifest.optional_host_permissions).toBeUndefined();
  });

  it('refuses any entry that is not one exact origin', () => {
    for (const bad of [
      '<all_urls>',
      '*://*/*',
      'https://*.example.com/*',
      'https://localhost:8443/api/*',
      'https://x/',
    ])
      expect(hostPermissionProblems([bad])).toHaveLength(1);
    expect(hostPermissionProblems('https://localhost:8443/*')).toHaveLength(1);
    expect(hostPermissionProblems(['https://api.example.com/*', 'http://localhost:8080/*'])).toEqual([]);
  });

  it('a build is reachable only for a granted origin or the Prism mock (which sends CORS itself)', () => {
    const granted = manifest.host_permissions;
    expect(apiOriginProblem('https://localhost:8443', granted)).toBeNull();
    expect(apiOriginProblem('https://localhost:8443/', granted)).toBeNull();
    expect(apiOriginProblem(DEFAULT_API_BASE_URL, granted)).toBeNull();
    expect(apiOriginProblem('https://localhost:9443', granted)).toMatch(/not in host_permissions/);
    expect(apiOriginProblem('http://localhost:8443', granted)).toMatch(/not in host_permissions/);
    expect(apiOriginProblem('https://api.yourtrust.example', granted)).toMatch(
      /"https:\/\/api\.yourtrust\.example\/\*"/,
    );
    expect(apiOriginProblem('https://api.yourtrust.example', ['https://api.yourtrust.example/*'])).toBeNull();
    expect(
      apiOriginProblem('https://api.yourtrust.example:444', ['https://api.yourtrust.example/*']),
    ).toBeNull();
    // Compared as Chrome does: host case-insensitive, a default port written out is the same origin.
    expect(apiOriginProblem('https://api.yourtrust.example', ['https://API.yourtrust.example/*'])).toBeNull();
    expect(
      apiOriginProblem('https://api.yourtrust.example', ['https://api.yourtrust.example:443/*']),
    ).toBeNull();
    expect(
      apiOriginProblem('https://api.yourtrust.example:444', ['https://api.yourtrust.example:443/*']),
    ).toMatch(/not in host_permissions/);
    expect(apiOriginProblem('not a url', granted)).toMatch(/not a URL/);
    expect(apiOriginProblem('ftp://localhost:8443', granted)).toMatch(/http\(s\)/);
  });
});
