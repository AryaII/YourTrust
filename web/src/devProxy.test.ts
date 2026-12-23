import { DEFAULT_PROXY_TARGET, devProxy } from './devProxy';

// CI-A-011 (3): the top-up `pay_url` is `/mock-gateway/topup/{id}`; under `npm run dev` it must reach the backend.
describe('dev proxy', () => {
  it('forwards /api, /admin/api and /mock-gateway/ to Prism by default', () => {
    expect(devProxy(undefined)).toEqual({
      '/api': DEFAULT_PROXY_TARGET,
      '/admin/api': DEFAULT_PROXY_TARGET,
      '/mock-gateway/': DEFAULT_PROXY_TARGET,
    });
    expect(devProxy('')).toEqual(devProxy(undefined));
  });

  it('sends every prefix to VITE_PROXY_TARGET when it is set', () => {
    const target = 'http://localhost:8080';
    expect(new Set(Object.values(devProxy(target)))).toEqual(new Set([target]));
    expect(Object.keys(devProxy(target))).toContain('/mock-gateway/');
  });
});
