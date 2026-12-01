/**
 * A file a plan step downloaded in the desktop app's browser, held for the
 * plan's step whose page takes it (`file.received`): a setup form's field, or
 * an agent's identity sheet.
 *
 * HELD IN MEMORY ONLY, never in storage, a request or a log: the page that
 * takes it fills it as a person choosing the file would, and saving it stays
 * the person's. One file per slot; a newer one replaces one never saved.
 *
 * HELD UNTIL SAVED: only once that page's own save succeeded is the app told
 * (`file.taken`), so it drops its copy. The app saves its copy to the person's
 * Downloads [FILE_TAKE_MS] after it arrived or when it quits, the safety net
 * for a reload, which drops a held file.
 */

/** A downloaded file's text, for one integration's slot. */
export interface HandedFile {
  kind: string;
  /** The setup form's field, or an agent's identity sheet ([identitySlot]). */
  field: string;
  name: string;
  text: string;
  /** Told once a page put it on its field, before any save. */
  filled?: () => void;
  /** Told once that page's save succeeded, so the app drops its own copy. */
  saved?: () => void;
}

const held = new Map<string, HandedFile>();
const listeners = new Set<() => void>();

const slot = (kind: string, field: string) => `${kind}\u0000${field}`;

/** The slot an agent's identity sheet takes a file in: no setup field is spelled so. */
export function identitySlot(seat: string): string {
  return `identity:${seat}`;
}

/** Hold a file for `kind`'s `field` until a page there saves it. */
export function handFile(file: HandedFile): void {
  held.set(slot(file.kind, file.field), file);
  for (const listener of listeners) listener();
}

/** The file held for `kind`'s `field`, left held until its page saves it. */
export function heldFile(kind: string, field: string): HandedFile | null {
  return held.get(slot(kind, field)) ?? null;
}

/** A page put `file` on its field: said once, for the step's report. */
export function fileFilled(file: HandedFile): void {
  file.filled?.();
}

/** `file`'s page saved it: let it go, tell whoever handed it, and every listener. */
export function fileSaved(file: HandedFile): void {
  const key = slot(file.kind, file.field);
  if (held.get(key) === file) held.delete(key);
  file.saved?.();
  for (const listener of listeners) listener();
}

/** Hear a file handed over or saved; returns the function that stops listening. */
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

/** Test seam: nothing held, nobody listening. */
export function resetHandoffForTest(): void {
  held.clear();
  listeners.clear();
}
