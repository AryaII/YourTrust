import '@testing-library/jest-dom/vitest';
import { configure } from '@testing-library/react';
import { createRequire } from 'node:module';
import { beforeEach } from 'vitest';
import { seedAnonId } from './anon';

/**
 * jsdom matches CSS selectors with nwsapi, which keeps compiled selectors in an LRU cache of 1000 entries.
 * Ant Design injects about 1700 rules, and every getComputedStyle call (Testing Library's role queries,
 * Ant Design's TextArea autosize) walks all of them in the same order, so the LRU evicts each selector just
 * before it is needed again: nothing hits, and every call recompiles every selector (about 50 ms per call).
 * That was most of the run time of the page tests. The cache only holds compiled matcher functions keyed by
 * the selector text (querySelector resolvers also keep their last context and results, which are checked or
 * collected again on every hit), so an unbounded one gives the same results. The cost is memory: entries stay
 * until the test file ends, when its jsdom is dropped. jsdom and nwsapi are pinned; if an upgrade moves these
 * internals or stops reading the caches, the check below fails loudly instead of the suite silently slowing.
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

// findBy*/waitFor wait 5 s instead of 1 s: Ant Design form validation and modals are slow on a 2-core CI runner.
configure({ asyncUtilTimeout: 5000 });

// Ant Design's Modal asks for pseudo-element styles, which jsdom does not implement (it logs an error).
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

// A fixed guest id on every page, so no test sees a random 「访客 xxxxxx」 (see src/test/anon.ts).
beforeEach(seedAnonId);
