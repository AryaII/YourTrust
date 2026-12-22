import '@testing-library/jest-dom/vitest';
import { configure } from '@testing-library/react';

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
