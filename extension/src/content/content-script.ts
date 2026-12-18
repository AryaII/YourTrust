/**
 * Content script. It is NOT declared in the manifest: the side panel injects it with chrome.scripting only after the
 * user presses "读取当前页面" (activeTab), and it answers one message type. It never reads the page on its own.
 */
import { readPage } from './readPage';

declare global {
  interface Window {
    __ytContentScript?: boolean;
  }
}

export const READ_PAGE = 'yt.readPage';

if (!window.__ytContentScript) {
  window.__ytContentScript = true;
  chrome.runtime.onMessage.addListener((msg: unknown, _sender, sendResponse) => {
    if (typeof msg === 'object' && msg !== null && (msg as { type?: unknown }).type === READ_PAGE) {
      sendResponse(readPage(document, location));
    }
    return false;
  });
}
