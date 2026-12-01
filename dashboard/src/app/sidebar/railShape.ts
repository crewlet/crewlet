/**
 * The sidebar's shape, as each reader left it: `full`, the rows under their
 * group headings, or `compact`, the kit's narrow rail of glyphs with each
 * named group folded into one tile (`Sidebar.tsx`).
 *
 * A CHOICE ABOUT ONE DESK, kept per reader in this browser the way a page's
 * kept range is (`lib/readerStore.ts`): it is nobody else's, so it is never the
 * engine's, and one browser shared by two people keeps each their own. A tab
 * that has not learned its reader keeps the choice for the visit.
 *
 * THE KIT DRAWS WHAT THIS SAYS ONLY ABOVE THE SHELL BREAKPOINT. Below it the
 * sidebar is the kit's drawer, which always has the room for the full list, so
 * the stored choice is left as it is and comes back when the window widens.
 *
 * ONE STORE FOR THE TAB, read by the frame (which hands the shape to the
 * kit's `AppShell`) and written by the fold control and `Mod+\`.
 *
 * THE DESKTOP APP'S BROWSER FOLDS IT FOR A WHILE, never for good: while its
 * browser is open beside the dashboard the rail is drawn compact
 * ([foldForBrowser]), the reader's own choice is neither read nor written,
 * and it is drawn again the moment the browser closes. A fold or an unfold
 * the reader makes meanwhile is theirs, and ends the override.
 */

import { useSyncExternalStore } from "react";
import { readerStore } from "~/lib/readerStore.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";

/** The two shapes the sidebar takes above the shell breakpoint. */
export type RailShape = "full" | "compact";

/**
 * STORAGE IS UNTRUSTED INPUT: anything but the one word that folds the rail
 * is the full sidebar, which is the shape every reader starts from.
 */
function railShapeOf(raw: unknown): RailShape {
  return raw === "compact" ? "compact" : "full";
}

const store = readerStore<RailShape>(STORAGE_KEYS.railShape, "full", railShapeOf);

/** The shape drawn over the reader's choice while the desktop browser is open, or null. */
let override: RailShape | null = null;
const overrideListeners = new Set<() => void>();

function setOverride(next: RailShape | null): void {
  if (override === next) return;
  override = next;
  for (const fn of overrideListeners) fn();
}

function subscribeOverride(fn: () => void): () => void {
  overrideListeners.add(fn);
  return () => overrideListeners.delete(fn);
}

/** The shape drawn now: the desktop browser's fold, else this reader's choice. */
export function useRailShape(): RailShape {
  const chosen = store.use();
  const held = useSyncExternalStore(subscribeOverride, () => override);
  return held ?? chosen;
}

/** Keep `shape` as this reader's choice, ending any fold the browser held. */
export function setRailShape(shape: RailShape): void {
  setOverride(null);
  store.write(shape);
}

/** Fold the sidebar, or unfold it, from the shape drawn now. */
export function toggleRailShape(): void {
  const drawn = override;
  setOverride(null);
  store.update((shape) => ((drawn ?? shape) === "compact" ? "full" : "compact"));
}

/** Fold the rail while the desktop app's browser is open, and give the reader's choice back when it closes. */
export function foldForBrowser(browserOpen: boolean): void {
  setOverride(browserOpen ? "compact" : null);
}
