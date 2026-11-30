/**
 * The field a setup plan points at: an integration's form field, or its own
 * way on, ringed by the kit's FieldSpotlight while Ask Crewlet fills it or
 * hands it to the person. One at a time; the screens read it, the drawer sets it.
 *
 * In the ENTRY with the bus: the screen that draws the field and the drawer
 * that names it are different chunks.
 */

import { useSyncExternalStore } from "react";

/** What a screen rings: whose field, the label pinned to it, and how. */
export interface Spotlight {
  /** The integration's kind and the requirement's field (`google_play`, `enabled`). */
  readonly kind: string;
  readonly field: string;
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

let current: Spotlight | null = null;
let seq = 0;
const listeners = new Set<() => void>();

function changed(): void {
  for (const l of listeners) l();
}

/** Ring a field until [clearSpotlight], replacing any other. */
export function spotlight(s: Omit<Spotlight, "seq">): void {
  seq += 1;
  current = { ...s, seq };
  changed();
}

/** Take the ring off: every ring, `kind`'s alone, or only `kind`'s `field`. */
export function clearSpotlight(kind?: string, field?: string): void {
  if (
    current === null ||
    (kind !== undefined && current.kind !== kind) ||
    (field !== undefined && current.field !== field)
  )
    return;
  current = null;
  changed();
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}

/** The ring on `kind`'s form, or on any form where `kind` is left out; null for none. */
export function useSpotlight(kind?: string): Spotlight | null {
  const s = useSyncExternalStore(
    subscribe,
    () => current,
    () => null,
  );
  return s !== null && (kind === undefined || s.kind === kind) ? s : null;
}
