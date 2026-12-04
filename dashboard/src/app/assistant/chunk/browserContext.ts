/**
 * What the person's own question from the desktop app carries of its browser
 * (ADR-0187): whether the browser is open, the site of the tab in front, and
 * whether Ask Crewlet works in it now; and, only while the person keeps the
 * composer's "Browser:" chip on the question, that page's address, title and
 * selection.
 *
 * NOTHING THE APP DID NOT GIVE. The site is named only while the app shows
 * the page in front (`lib/desktop/front.ts`), which it does only for a site
 * this engine may read; the page is read only then, only on the site the
 * person added and only in the tab the app showed in front, by its id, so
 * the app refuses a read of a tab no longer there rather than ask the person
 * about whatever is in front now. The address goes
 * with no query, fragment or credentials, and each value within the engine's
 * bound: a long title or selection is cut, never a reason to refuse the
 * question, and an address past its bound sends the site alone.
 */

import {
  ASSISTANT_BROWSER_PAGE_URL_MAX_BYTES,
  ASSISTANT_BROWSER_SELECTION_MAX_BYTES,
  ASSISTANT_PAGE_VALUE_MAX_BYTES,
  type AssistantBrowserContext,
  type AssistantBrowserPage,
} from "~/contract/assistant.ts";
import { bytesOf, clipUtf8 } from "~/lib/clip.ts";
import type { BrowserSnapshot } from "~/lib/desktop/bridge.ts";
import { hasDesktop, invokeDesktop } from "~/lib/desktop/desktop.ts";
import { bareAddress, frontSite, frontTab, hostKey, type FrontTab } from "~/lib/desktop/front.ts";

/**
 * How long a question waits for the page's selection before it goes without
 * one: a second and a half, a local read of a page already allowed, so a page
 * slow to answer delays the person's question by at most that.
 */
export const SELECTION_WAIT_MS = 1_500;

/** The reads a question makes, replaced in a test: `read` reads the selection in tab `tabId`. */
export interface BrowserContextDeps {
  read?: (tabId: string) => Promise<BrowserSnapshot>;
  wait?: number;
}

/**
 * The browser as the person's question finds it now, with the page where
 * `added` is the site the person added it on and it is still in front; null
 * where the app shows no browser to this dashboard.
 */
export async function browserContextNow(
  added: string | null,
  deps: BrowserContextDeps = {},
): Promise<AssistantBrowserContext | null> {
  const now = frontTab();
  if (now === null) return null;
  const site = frontSite();
  const context: AssistantBrowserContext = {
    open: now.open,
    ...(site !== null ? { site } : {}),
    ...(now.working ? { working: true } : {}),
  };
  if (site === null || added !== site) return context;
  const page = await pageIn(now, site, deps);
  return page === null ? context : { ...context, page };
}

/**
 * The page in front on `site`: its address, title and selection from one
 * read where the app can make it, else the address and title it showed.
 */
async function pageIn(
  now: FrontTab,
  site: string,
  deps: BrowserContextDeps,
): Promise<AssistantBrowserPage | null> {
  let url = now.url ?? "";
  let title = now.title ?? "";
  let selection = "";
  // WHILE ASK CREWLET WORKS THERE the page is its run's: no read of the
  // person's beside it, and no selection. A tab the app named no id for is
  // not read either: a read of the tab in front could ask the person.
  const tabId = now.working ? null : now.tabId;
  const read = deps.read ?? (hasDesktop("browser.read") ? readSelection : null);
  if (tabId !== null && read !== null) {
    const snap = await withinWait(read(tabId), deps.wait ?? SELECTION_WAIT_MS);
    // ONE PAGE: the address, title and selection of the same read, on the site added.
    if (snap !== null && hostKey(snap.url, true) === site) {
      ({ url, title } = snap);
      selection = snap.selection ?? "";
    }
  }
  const address = bareAddress(url);
  if (address === null || bytesOf(address) > ASSISTANT_BROWSER_PAGE_URL_MAX_BYTES) return null;
  const page: AssistantBrowserPage = { url: address };
  if (title !== "") page.title = clipUtf8(title, ASSISTANT_PAGE_VALUE_MAX_BYTES);
  if (selection.trim() !== "") {
    page.selection = clipUtf8(selection, ASSISTANT_BROWSER_SELECTION_MAX_BYTES);
  }
  return page;
}

/** Tab `tabId`'s selection, read with nothing else. */
function readSelection(tabId: string): Promise<BrowserSnapshot> {
  return invokeDesktop("browser.read", { outline: false, selection: true, tabId });
}

/** `answer`, or null once `ms` pass or it fails. */
async function withinWait<T>(answer: Promise<T>, ms: number): Promise<T | null> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<null>((done) => {
    timer = setTimeout(() => done(null), ms);
  });
  try {
    return await Promise.race([answer.catch(() => null), late]);
  } finally {
    clearTimeout(timer);
  }
}
