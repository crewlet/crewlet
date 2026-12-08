/**
 * The tab in front of the desktop app's browser, as the app last showed this
 * dashboard (`browser.state` once, then each `browser.changed`): whether the
 * browser is open, the page's address and title, and whether Ask Crewlet
 * works in a scope there now.
 *
 * THE APP DECIDES WHAT IS SHOWN. It gives a page's address and title only
 * while this engine may read that page's site, and null otherwise, so a tab on
 * any other site is never named here, nor in what a question carries from it
 * (`app/assistant/chunk/browserContext.ts`).
 */

import { ASSISTANT_BROWSER_SITE_MAX_BYTES } from "~/contract/assistant.ts";
import { bytesOf } from "~/lib/clip.ts";
import type { BrowserState } from "./bridge.ts";

/** The tab in front as the app last showed it. */
export interface FrontTab {
  open: boolean;
  /** The page's address, only while this engine may read its site; null otherwise. */
  url: string | null;
  title: string | null;
  /** The app's id of that tab, null where it gave none. */
  tabId: string | null;
  /** A scope is live: Ask Crewlet works in the browser now. */
  working: boolean;
}

let front: FrontTab | null = null;
const listeners = new Set<() => void>();

/**
 * The app showed the browser as `shown` says: a `browser.changed`, its
 * `activeTabId` as `tabId`, or a read of `browser.state`. An older app's read
 * names no scope, so it keeps what the last event said rather than ending it.
 */
export function noteFront(shown: BrowserState): void {
  const working = shown.scopeId === undefined ? (front?.working ?? false) : shown.scopeId !== null;
  const { open, url, title } = shown;
  front = { open, url, title, tabId: shown.tabId ?? null, working };
  for (const listener of listeners) listener();
}

/** The tab in front as last shown, or null before the app showed it. */
export function frontTab(): FrontTab | null {
  return front;
}

/** Hear the tab in front change; returns the function that stops listening. */
export function onFront(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/**
 * A host as a browser reads it (ASCII, lower case, no port, no trailing dot),
 * from a bare host or, with `isURL`, a web page's address; null for neither.
 */
export function hostKey(raw: string, isURL = false): string | null {
  if (!isURL && /[/?#@\\\s]/.test(raw)) return null;
  try {
    const url = new URL(isURL ? raw : `https://${raw}/`);
    if (isURL && url.protocol !== "https:" && url.protocol !== "http:") return null;
    return url.hostname.replace(/\.$/, "") || null;
  } catch {
    return null;
  }
}

/**
 * A web page's address alone: no query, fragment or credentials, which carry
 * what the person typed or a session's token; null for anything but an http
 * or https address.
 */
export function bareAddress(raw: string): string | null {
  try {
    const url = new URL(raw);
    if (url.protocol !== "https:" && url.protocol !== "http:") return null;
    return `${url.origin}${url.pathname}`;
  } catch {
    return null;
  }
}

/**
 * The site of the page in front while the app shows it, or null. A host past
 * the engine's bound for a site is named nowhere, so it never costs the
 * person their question.
 */
export function frontSite(): string | null {
  const site = front?.open && front.url !== null ? hostKey(front.url, true) : null;
  return site !== null && bytesOf(site) <= ASSISTANT_BROWSER_SITE_MAX_BYTES ? site : null;
}

/** Test seam: nothing shown, nobody listening. */
export function resetFrontForTest(): void {
  front = null;
  listeners.clear();
}
