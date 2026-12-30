import '@testing-library/jest-dom/vitest';
import { configure } from '@testing-library/react';
import { createRequire } from 'node:module';

/**
 * The same fix as web/src/test/setup.ts (journal 20261223-0430-c-frontend-test-speed): jsdom matches CSS selectors
 * with nwsapi, which keeps compiled selectors in an LRU cache of 1000 entries. Ant Design injects more rules than
 * that, and every getComputedStyle call (Testing Library's role queries) walks all of them in the same order, so the
 * LRU evicts each selector just before it is needed again and every call recompiles every selector. An unbounded
 * cache gives the same results; entries stay until the test file ends. jsdom and nwsapi are pinned (the same
 * versions as web/); if an upgrade moves these internals, the check below fails loudly.
 */
function unboundSelectorCaches() {
  const require = createRequire(import.meta.url);
  const utils = require('jsdom/lib/jsdom/living/generated/utils.js') as {
    implForWrapper: (w: unknown) => Record<string, unknown>;
  };
  const selectors = require('jsdom/lib/jsdom/living/helpers/selectors.js') as {
    matchesDontThrow: (el: unknown, selector: string) => boolean;
    addNwsapi: (node: unknown) => unknown;
  };
  const root = utils.implForWrapper(document.documentElement);
  // Both engines are created lazily: the one style matching uses, and the one behind matches()/querySelector().
  selectors.matchesDontThrow(root, '*');
  selectors.addNwsapi(root);
  const doc = utils.implForWrapper(document);
  const resolvers: Map<string, unknown>[] = [];
  for (const engine of [doc._nwsapiDontThrow, doc._nwsapi] as Record<string, unknown>[]) {
    for (const name of ['matchLambdas', 'selectLambdas', 'matchResolvers', 'selectResolvers']) {
      const cache = engine?.[name] as Record<string, unknown> | undefined;
      if (!cache || typeof cache.get !== 'function') {
        throw new Error(`src/test/setup.ts: nwsapi cache ${name} not found; jsdom or nwsapi changed`);
      }
      const map = new Map<string, unknown>();
      cache.get = (k: string) => map.get(k);
      cache.set = (k: string, v: unknown) => void map.set(k, v);
      cache.has = (k: string) => map.has(k);
      cache.clear = () => map.clear();
      if (name === 'matchResolvers') resolvers.push(map);
    }
  }
  // Prove that matching (the path getComputedStyle uses) and matches() really go through the new caches.
  const probe = 'html.yt-nwsapi-cache-probe';
  selectors.matchesDontThrow(root, probe);
  document.documentElement.matches(probe);
  if (!resolvers.every((m) => m.has(probe))) {
    throw new Error('src/test/setup.ts: nwsapi no longer reads its exported caches; jsdom or nwsapi changed');
  }
}
unboundSelectorCaches();

// findBy*/waitFor wait 5 s instead of 1 s, as in web/src/test/setup.ts: Ant Design forms and drawers are slow on a
// 2-core CI runner. It only changes how long a failing wait takes; a passing test is as fast as before.
configure({ asyncUtilTimeout: 5000 });

// Ant Design's Modal and Drawer ask for pseudo-element styles, which jsdom does not implement (it logs an error).
const getComputedStyle = window.getComputedStyle.bind(window);
window.getComputedStyle = (elt: Element) => getComputedStyle(elt);

// Ant Design reads matchMedia; jsdom does not provide it.
if (!window.matchMedia) {
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }) as MediaQueryList;
}
