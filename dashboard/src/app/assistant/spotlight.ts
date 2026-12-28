/**
 * The field a plan points at, ringed by the kit's FieldSpotlight: a setup
 * form's field by its integration and requirement, or any field a screen draws
 * by its label. One at a time; the screens read it, the drawer sets it.
 *
 * In the ENTRY with the bus: the screen that draws the field and the drawer
 * that names it are different chunks.
 */

import { useSyncExternalStore } from "react";

/** How a field is ringed: the label pinned to it, and how. */
interface Ring {
  readonly label: string;
  /** `success` once the value is saved; `accent` while it is filled or pointed at. */
  readonly tone: "accent" | "success";
  /** The ring breathes while the field is being filled. */
  readonly pulse: boolean;
  /** Move focus into the field once it is drawn: a hand-off the person types into. */
  readonly focus: boolean;
  /** Tells two requests for one field apart, so a screen reveals each once. */
  readonly seq: number;
}

/** A setup form's field: the integration's kind and the requirement's field (`google_cloud`, `enabled`). */
export interface Spotlight extends Ring {
  readonly kind: string;
  readonly field: string;
}

/**
 * The fields the screen at `path` draws under these labels, as the page
 * context's view outline names them (`view.ts`): what an approved change
 * changed, so any screen is ringed with no code of its own.
 */
export interface NamedSpotlight extends Ring {
  readonly names: readonly string[];
  readonly path: readonly string[];
  /**
   * What `screen` draws under `names`. The setter brings the search, so it is
   * in the setter's chunk and not in the first load (`app/lazy.test.tsx`).
   */
  readonly find: (screen: Element, names: readonly string[]) => Element[];
}

let current: Spotlight | NamedSpotlight | null = null;
let seq = 0;
const listeners = new Set<() => void>();

function changed(): void {
  for (const l of listeners) l();
}

/** Ring a field until [clearSpotlight], replacing any other. */
export function spotlight(s: Omit<Spotlight, "seq"> | Omit<NamedSpotlight, "seq">): void {
  seq += 1;
  current = { ...s, seq };
  changed();
}

/**
 * Take the ring off: every ring, `kind`'s alone, or only `kind`'s `field`. A
 * ring by label goes only with every ring: no setup step names it.
 */
export function clearSpotlight(kind?: string, field?: string): void {
  if (current === null) return;
  if (kind !== undefined && ("names" in current || current.kind !== kind)) return;
  if (field !== undefined && ("names" in current || current.field !== field)) return;
  current = null;
  changed();
}

/** Take the ring numbered `seq` off, if it is still the one drawn. */
export function clearRing(seq: number): void {
  if (current?.seq !== seq) return;
  current = null;
  changed();
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}

function useCurrent(): Spotlight | NamedSpotlight | null {
  return useSyncExternalStore(
    subscribe,
    () => current,
    () => null,
  );
}

/** The ring on `kind`'s form, or on any form where `kind` is left out; null for none. */
export function useSpotlight(kind?: string): Spotlight | null {
  const s = useCurrent();
  return s !== null && !("names" in s) && (kind === undefined || s.kind === kind) ? s : null;
}

/** The ring a screen's fields wear by their labels; null for none. */
export function useNamedSpotlight(): NamedSpotlight | null {
  const s = useCurrent();
  return s !== null && "names" in s ? s : null;
}
