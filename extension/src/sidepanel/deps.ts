import { makeApi, type Api } from '../api/http';
import { ExtSession } from '../auth/session';
import type { PageInfo } from '../content/readPage';
import { localStore, sessionStore, type KeyValueStore } from '../lib/storage';
import { makeTelemetry, type Telemetry } from '../lib/telemetry';
import { PrivacySettingsStore } from '../settings/privacy';
import { API_BASE_URL } from '../shared/config';

const READ_PAGE = 'yt.readPage';

export interface TabPage {
  page: PageInfo;
  tabId?: number;
}

/** The active tab is a browser page, a local file or a new tab (E23). */
export class UnsupportedPageError extends Error {}

/** The active tab's site is on the skip list (E11): the page is not read. */
export class SkippedPageError extends Error {}

/** Returns true when the page at this address must not be read (skip list). */
export type ReadGuard = (url: string) => boolean;

/** What the panel needs; tests pass fakes (the API is mocked at the fetch boundary). */
export interface PanelDeps {
  read: (skip?: ReadGuard) => Promise<TabPage>;
  session: ExtSession;
  api: Api;
  telemetry: Telemetry;
  /** Extension-local storage: refresh token, anon_id. */
  local: KeyValueStore;
  /** Memory-only storage: the 5-second lookup reuse. */
  cache: KeyValueStore;
  /** Privacy settings (FR-PL-4). */
  settings: PrivacySettingsStore;
}

/**
 * Injects the content script into the active tab and asks it for the page info. Opening the panel from the toolbar
 * icon is the user's action that grants `activeTab`; nothing is read before that (FR-PL-1, FR-PL-4).
 */
export async function readActiveTab(skip?: ReadGuard): Promise<TabPage> {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (tab?.id === undefined) throw new Error('no active tab');
  if (tab.url !== undefined && !/^https?:/i.test(tab.url)) throw new UnsupportedPageError();
  // E11: a site on the skip list is not even read (the panel checks the page URL again after reading).
  if (tab.url !== undefined && skip?.(tab.url)) throw new SkippedPageError();
  try {
    await chrome.scripting.executeScript({ target: { tabId: tab.id }, files: ['content-script.js'] });
  } catch (e) {
    // Chrome refuses to inject into chrome://, edge://, the web store and other extensions' pages.
    if (/cannot access a |chrome:|edge:|extensions gallery|web store/i.test(String(e)))
      throw new UnsupportedPageError();
    throw e;
  }
  const page = (await chrome.tabs.sendMessage(tab.id, { type: READ_PAGE })) as PageInfo;
  return { page, tabId: tab.id };
}

export function makeDeps(): PanelDeps {
  const local = localStore();
  const session = new ExtSession({ store: local, baseUrl: API_BASE_URL });
  const api = makeApi(API_BASE_URL, session.fetch);
  const telemetry = makeTelemetry({ session, api, tokenless: makeApi(API_BASE_URL), store: local });
  const settings = new PrivacySettingsStore({ store: local, session, api });
  return { read: readActiveTab, session, api, telemetry, local, cache: sessionStore(), settings };
}
