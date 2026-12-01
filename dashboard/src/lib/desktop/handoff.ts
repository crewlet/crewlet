/**
 * A file a plan step downloaded in the desktop app's browser, on its way to
 * the setup form's field that takes it (`file.received`).
 *
 * HELD IN MEMORY ONLY, never in storage, a request or a log: the form takes it
 * as a person choosing the file would, and saving it stays the person's. One
 * file per field; a newer one replaces one the form never took.
 *
 * HELD FOR AS LONG AS THE APP KEEPS IT ([FILE_TAKE_MS]): a file the form has
 * not taken by then is dropped, since the app has saved it to Downloads, so a
 * form opened later never takes it and calls it attached.
 */

import { FILE_TAKE_MS } from "./bridge.ts";

/** A downloaded file's text, for one integration's field. */
export interface HandedFile {
  kind: string;
  field: string;
  name: string;
  text: string;
  /** Told once the form took it, so the app drops its own copy. */
  taken?: () => void;
  /** Told when the form never took it (too late, or replaced): the app saved it to Downloads. */
  missed?: () => void;
}

const waiting = new Map<string, { file: HandedFile; timer: ReturnType<typeof setTimeout> }>();
const listeners = new Set<() => void>();

const slot = (kind: string, field: string) => `${kind}\u0000${field}`;

/** Let go of the file waiting in `key`, telling whoever handed it that it was `taken` or missed. */
function release(key: string, taken: boolean): HandedFile | null {
  const held = waiting.get(key);
  if (!held) return null;
  clearTimeout(held.timer);
  waiting.delete(key);
  if (taken) held.file.taken?.();
  else held.file.missed?.();
  return held.file;
}

/** Hand a file to the form for `kind`'s `field`, for as long as the app keeps it. */
export function handFile(file: HandedFile): void {
  const key = slot(file.kind, file.field);
  release(key, false);
  waiting.set(key, { file, timer: setTimeout(() => release(key, false), FILE_TAKE_MS) });
  for (const listener of listeners) listener();
}

/** Take the file waiting for `kind`'s `field`, once, telling whoever handed it. */
export function takeHandedFile(kind: string, field: string): HandedFile | null {
  return release(slot(kind, field), true);
}

/** Hear a file handed over; returns the function that stops listening. */
export function onHandedFile(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** The text of a file's base64 bytes, or null for bytes that are not UTF-8 text. */
export function fileText(base64: string): string | null {
  try {
    const bin = atob(base64);
    const bytes = Uint8Array.from(bin, (c) => c.charCodeAt(0));
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  } catch {
    return null;
  }
}

/** Test seam: nothing waiting, nobody listening. */
export function resetHandoffForTest(): void {
  for (const { timer } of waiting.values()) clearTimeout(timer);
  waiting.clear();
  listeners.clear();
}
