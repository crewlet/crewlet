/**
 * The person's turn in the desktop app's browser, by the scope it is in
 * (`browser.changed`'s `waiting`): a step there waiting for them to allow it
 * (`approval`), or a hand-off waiting for Continue (`handoff`). Live only, as
 * the app last said it; an older app never says, and nothing is drawn for it.
 */

import type { EventPayloads } from "./bridge.ts";

/** What the person's turn in the browser is. */
export type BrowserWaiting = NonNullable<EventPayloads["browser.changed"]["waiting"]>;

const waiting = new Map<string, BrowserWaiting>();
const listeners = new Set<() => void>();

/** Note what `scopeId` waits on now; null for nothing. */
export function noteWaiting(scopeId: string | null, now: BrowserWaiting | null | undefined): void {
  if (scopeId === null) return;
  if ((waiting.get(scopeId) ?? null) === (now ?? null)) return;
  if (now) waiting.set(scopeId, now);
  else waiting.delete(scopeId);
  for (const listener of listeners) listener();
}

/** What `scopeId` waits on now, or null. */
export function waitingIn(scopeId: string): BrowserWaiting | null {
  return waiting.get(scopeId) ?? null;
}

/** Hear a scope's wait change; returns the function that stops listening. */
export function onWaiting(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Test seam: nothing waiting, nobody listening. */
export function resetWaitingForTest(): void {
  waiting.clear();
  listeners.clear();
}
