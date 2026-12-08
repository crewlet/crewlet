/**
 * The page each browser scope of this tab is on, as the desktop app last
 * showed it: its address, title and a small still of it, for the live page
 * card a run draws in the chat.
 *
 * THE STILL STAYS IN THIS TAB. It is the screenshot this tab's own read asked
 * the app for (`browser.read` with `screenshot`), kept in memory as an image
 * address and never in storage, a report or a request: the engine reads the
 * page as its outline alone. A reload forgets it, and the next read takes
 * another.
 */

import type { EncodedImage } from "./bridge.ts";

/** A scope's page as the card draws it. */
export interface ScopePage {
  url: string;
  title: string;
  /** The page's still as an image address (`data:image/...`), or null before one is read. */
  still: string | null;
  /** The page is loading (`browser.changed`'s `loading`). */
  loading: boolean;
}

const pages = new Map<string, ScopePage>();
const listeners = new Set<() => void>();

function tell(): void {
  for (const listener of listeners) listener();
}

/** A read of `scopeId`'s page answered: its address, title and still. */
export function notePageRead(
  scopeId: string,
  read: { url: string; title: string; screenshot?: EncodedImage | undefined },
): void {
  const still = read.screenshot
    ? `data:${read.screenshot.mime};base64,${read.screenshot.data}`
    : (pages.get(scopeId)?.still ?? null);
  pages.set(scopeId, { url: read.url, title: read.title, still, loading: false });
  tell();
}

/** The app said `scopeId`'s page moved or is loading (`browser.changed`). */
export function notePageMoved(
  scopeId: string,
  moved: { url: string | null; title: string | null; loading: boolean },
): void {
  const was = pages.get(scopeId);
  if (!was && moved.url === null) return;
  const url = moved.url ?? was?.url ?? "";
  // A NEW ADDRESS'S STILL IS NOT THE OLD PAGE'S: it waits for the next read.
  const still = was && was.url === url ? was.still : null;
  pages.set(scopeId, {
    url,
    title: moved.title ?? was?.title ?? "",
    still,
    loading: moved.loading,
  });
  tell();
}

/** Forget `scopeId`'s page: its scope is over. */
export function forgetPage(scopeId: string): void {
  if (pages.delete(scopeId)) tell();
}

/** `scopeId`'s page as last shown, or null before the app showed one. */
export function pageOf(scopeId: string): ScopePage | null {
  return pages.get(scopeId) ?? null;
}

/** Hear a scope's page change; returns the function that stops listening. */
export function onPage(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Test seam: no page, nobody listening. */
export function resetPagesForTest(): void {
  pages.clear();
  listeners.clear();
}
