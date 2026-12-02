/**
 * A file a plan step downloaded in the desktop app's browser, held for the
 * plan's step whose page takes it (`file.received`): a setup form's field, or
 * an agent's identity sheet.
 *
 * HELD IN MEMORY ONLY, never in storage, a request or a log: the page that
 * takes it fills it as a person choosing the file would, and saving it stays
 * the person's. A reload, and so a sign-out, which reloads, drops it.
 *
 * OWNED BY ITS STEP: it is offered to its page only once that plan step's own
 * button opened it ([armFile]), and that page takes it once, so another visit
 * to the form or the sheet never takes it. It is let go once its page saves it
 * (or the person saves another value there), once a newer file takes its
 * slot, once its plan is stopped or no longer the conversation's active one
 * ([keepFilesOf], [letGoPlan]), and [FILE_HOLD_MS] after it arrived, when the
 * app has saved its own copy to Downloads.
 */

import { FILE_HOLD_MS } from "./bridge.ts";

/** A downloaded file's text, for one integration's slot. */
export interface HandedFile {
  kind: string;
  /** The setup form's field, or an agent's identity sheet ([identitySlot]). */
  field: string;
  name: string;
  text: string;
  /** The conversation, plan and upload step the file is held for. */
  conversation: string;
  plan: string;
  step: string;
  /** Told once a page put it on its field, before any save. */
  filled?: () => void;
  /** Told once that page saved it, so the app drops its own copy. */
  saved?: () => void;
  /** Told when it is let go unsaved: the app's copy goes to Downloads. */
  dropped?: () => void;
}

interface Held {
  file: HandedFile;
  /** Its step's own button opened its page, which may now take it. */
  armed: boolean;
  timer: ReturnType<typeof setTimeout>;
}

const held = new Map<string, Held>();
const listeners = new Set<() => void>();

const slot = (kind: string, field: string) => `${kind}\u0000${field}`;

function tell(): void {
  for (const listener of listeners) listener();
}

/** Let go of the file in `key` unsaved, saying so to whoever handed it. */
function drop(key: string): void {
  const h = held.get(key);
  if (!h) return;
  clearTimeout(h.timer);
  held.delete(key);
  h.file.dropped?.();
  tell();
}

/** The slot an agent's identity sheet takes a file in: no setup field is spelled so. */
export function identitySlot(seat: string): string {
  return `identity:${seat}`;
}

/** Hold a file for `kind`'s `field` until its page saves it, for at most [FILE_HOLD_MS]. */
export function handFile(file: HandedFile): void {
  const key = slot(file.kind, file.field);
  drop(key);
  held.set(key, { file, armed: false, timer: setTimeout(() => drop(key), FILE_HOLD_MS) });
  tell();
}

/** The file waiting in `kind`'s `field` for `plan`'s `step`, offered or not: what that step says is ready. */
export function waitingFile(
  kind: string,
  field: string,
  plan: string,
  step: string,
): HandedFile | null {
  const file = held.get(slot(kind, field))?.file;
  return file && file.plan === plan && file.step === step ? file : null;
}

/** Offer the file waiting for `plan`'s `step` to its page: that step's own button opened it. */
export function armFile(kind: string, field: string, plan: string, step: string): boolean {
  const h = held.get(slot(kind, field));
  if (!h || h.file.plan !== plan || h.file.step !== step) return false;
  h.armed = true;
  tell();
  return true;
}

/** The file a page for `kind`'s `field` may take: one its step's button offered it. */
export function heldFile(kind: string, field: string): HandedFile | null {
  const h = held.get(slot(kind, field));
  return h?.armed ? h.file : null;
}

/** A page put `file` on its field: said for the step's report, and it is offered no more. */
export function fileFilled(file: HandedFile): void {
  const h = held.get(slot(file.kind, file.field));
  if (h?.file === file) h.armed = false;
  file.filled?.();
}

/** `file`'s page saved it: let it go, tell whoever handed it, and every listener. */
export function fileSaved(file: HandedFile): void {
  const key = slot(file.kind, file.field);
  const h = held.get(key);
  if (h?.file !== file) return;
  clearTimeout(h.timer);
  held.delete(key);
  file.saved?.();
  tell();
}

/** Let go of `file` unsaved, where it is still held: the app could not keep its copy. */
export function letGo(file: HandedFile): void {
  const key = slot(file.kind, file.field);
  if (held.get(key)?.file === file) drop(key);
}

/** Let go of every file held for `plan`: the person stopped it. */
export function letGoPlan(plan: string): void {
  for (const [key, h] of [...held]) if (h.file.plan === plan) drop(key);
}

/** Let go of every file but those held for `plan` in `conversation` (null: none). */
export function keepFilesOf(conversation: string | null, plan: string | null): void {
  for (const [key, h] of [...held]) {
    if (h.file.conversation !== conversation || h.file.plan !== plan) drop(key);
  }
}

/** Hear a file handed over, offered, saved or let go; returns the function that stops listening. */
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
  for (const { timer } of held.values()) clearTimeout(timer);
  held.clear();
  listeners.clear();
}
