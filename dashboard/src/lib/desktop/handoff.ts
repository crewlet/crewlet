/**
 * A file a plan step downloaded in the desktop app's browser, on its way to
 * the setup form's field that takes it (`file.received`).
 *
 * HELD IN MEMORY ONLY, never in storage, a request or a log: the form takes it
 * as a person choosing the file would, and saving it stays the person's. One
 * file per field; a newer one replaces one the form never took.
 */

/** A downloaded file's text, for one integration's field. */
export interface HandedFile {
  kind: string;
  field: string;
  name: string;
  text: string;
  /** Told once the form took it, so the app drops its own copy. */
  taken?: () => void;
}

const waiting = new Map<string, HandedFile>();
const listeners = new Set<() => void>();

const slot = (kind: string, field: string) => `${kind}\u0000${field}`;

/** Hand a file to the form for `kind`'s `field`. */
export function handFile(file: HandedFile): void {
  waiting.set(slot(file.kind, file.field), file);
  for (const listener of listeners) listener();
}

/** Take the file waiting for `kind`'s `field`, once, telling whoever handed it. */
export function takeHandedFile(kind: string, field: string): HandedFile | null {
  const key = slot(kind, field);
  const file = waiting.get(key) ?? null;
  waiting.delete(key);
  file?.taken?.();
  return file;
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
  waiting.clear();
  listeners.clear();
}
