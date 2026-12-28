/**
 * A file a plan step downloaded in the desktop app's browser, held for the
 * plan's step whose page takes it (`file.received`): a field of a setup form, an
 * agent's own at a module included, or an agent's identity sheet.
 *
 * THE APP HOLDS IT, THIS TAB ROUTES IT. The desktop app saves a copy to the
 * person's Downloads as the file arrives and says so itself, keeps the file's
 * bytes for the dashboard (`file.hold`, for [FILE_HOLD_MS] after it arrived)
 * and answers for them across a reload (`file.list`, `file.get`); it says
 * when it lets one go (`file.released`: taken, or left to Downloads).
 * This tab keeps only where each file goes (its plan, its step, its page's
 * slot) and where it is now, in session storage, which a reload of this tab
 * keeps and no other tab reads; the bytes are read from the app when a page
 * takes them and kept in memory only, never in storage, a request or a log.
 *
 * OWNED BY ITS STEP: it is offered to its page only once that plan step's own
 * button opened it ([armFile]), or taken by that step's own save, and that
 * page takes it once. It is let go once its page saves it (the app is told,
 * `file.taken`) or the person saves another value there, once a newer file
 * takes its slot, and once its plan is stopped or no longer the conversation's
 * active one ([keepFilesOf], [letGoPlan]); the app then lets its held copy go
 * when its hold ends, as it does any file nobody took.
 */

import { FILE_TAKE_MS, type HeldFile, type EventPayloads } from "./bridge.ts";
import { hasDesktop, invokeDesktop } from "./desktop.ts";
import { noteFile } from "./scopes.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";

/** Where a routed file is now: held by the app until a time, or only in the person's Downloads. */
export type FileWhere = { at: "app"; until: number } | { at: "downloads" };

/** A downloaded file, routed to one plan step's page. */
export interface HandedFile {
  /** The app's id for it (`file.received`, `file.list`). */
  fileId: string;
  /** The browser step's scope it arrived in, whose report names it. */
  scopeId: string;
  kind: string;
  /** A setup form's field ([formSlot]), or an agent's identity sheet ([identitySlot]). */
  field: string;
  name: string;
  /** The conversation, plan and upload step the file is held for. */
  conversation: string;
  plan: string;
  step: string;
  where: FileWhere;
}

/**
 * How many routed files a tab remembers: far more than one plan's file
 * steps, so a file is never forgotten while its hold runs.
 */
const ROUTES_MAX = 16;

/** The files whose page's step button offered them, by id: this page view only. */
const armed = new Set<string>();
/** The files' text, by id, read from the app once: memory only. */
const texts = new Map<string, string>();
const listeners = new Set<() => void>();

/** One read of the routes, shared until they change, so a render reads them as one value. */
let cache: readonly HandedFile[] | null = null;
/**
 * When this page last routed a file or heard its hold, by a count that a list
 * of the app's files is read against: a list asked for before then cannot
 * say the file left.
 */
const heard = new Map<string, number>();
let heardAt = 0;
/** The app answered what it holds since this page started (`file.list`), or could not say. */
let listed = false;
/**
 * How long a page waits on the app's list before what this tab routes is
 * final: the app answers its own list in milliseconds, so five seconds is an
 * app that will not, and a step with no file then says so rather than wait.
 */
const LIST_WAIT_MS = 5_000;
/** The wait on the app's list, from the first ask or the first listener, whichever is first. */
let listWait: number | undefined;

const slot = (f: Pick<HandedFile, "kind" | "field">) => `${f.kind}\u0000${f.field}`;

function whereOf(v: unknown): FileWhere | null {
  const w = v as Partial<{ at: string; until: unknown }> | null;
  if (w?.at === "app" && typeof w.until === "number") return { at: "app", until: w.until };
  if (w?.at === "downloads") return { at: "downloads" };
  return null;
}

/** STORAGE IS UNTRUSTED INPUT: anything but well-formed routes is none. */
function read(): readonly HandedFile[] {
  if (cache) return cache;
  let out: HandedFile[] = [];
  try {
    const raw: unknown = JSON.parse(sessionStorage.getItem(STORAGE_KEYS.desktopFiles) ?? "[]");
    if (Array.isArray(raw)) {
      out = raw.flatMap((v): HandedFile[] => {
        const f = v as Partial<Record<keyof HandedFile, unknown>>;
        const where = whereOf(f.where);
        const strings = [
          f.fileId,
          f.scopeId,
          f.kind,
          f.field,
          f.name,
          f.conversation,
          f.plan,
          f.step,
        ];
        if (!where || !strings.every((s) => typeof s === "string")) return [];
        const [fileId, scopeId, kind, field, name, conversation, plan, step] = strings as string[];
        return [
          {
            fileId: fileId!,
            scopeId: scopeId!,
            kind: kind!,
            field: field!,
            name: name!,
            conversation: conversation!,
            plan: plan!,
            step: step!,
            where,
          },
        ];
      });
    }
  } catch {
    out = [];
  }
  cache = out.slice(-ROUTES_MAX);
  return cache;
}

function write(files: readonly HandedFile[]): void {
  cache = files.slice(-ROUTES_MAX);
  try {
    sessionStorage.setItem(STORAGE_KEYS.desktopFiles, JSON.stringify(cache));
  } catch {
    // A blocked store: the routes live for this page view only.
  }
  for (const listener of listeners) listener();
}

/** Change the routed file `fileId`, if this tab routes it. */
function update(fileId: string, change: (f: HandedFile) => HandedFile | null): void {
  const files = read();
  const at = files.findIndex((f) => f.fileId === fileId);
  if (at < 0) return;
  const next = change(files[at]!);
  if (next === null) {
    armed.delete(fileId);
    texts.delete(fileId);
  }
  write(
    next === null ? files.filter((_, i) => i !== at) : files.map((f, i) => (i === at ? next : f)),
  );
}

/** The slot an agent's identity at one lane takes a file in: no setup field is spelled so. */
export function identitySlot(seat: string, lane: string): string {
  return `identity:${seat}:${lane}`;
}

/** The slot of `field` on a setup form: the company's, or the agent `seat`'s own at a module. */
export function formSlot(field: string, seat?: string): string {
  return seat ? `agent:${seat}:${field}` : field;
}

/**
 * Route a file the app holds to its plan step's page, its text where the
 * event carried it. A newer file takes an older one's slot: that one is let
 * go, and the app lets its held copy go when its hold ends.
 */
export function handFile(file: HandedFile, text?: string | null): void {
  for (const older of read().filter((f) => slot(f) === slot(file) && f.fileId !== file.fileId)) {
    letGo(older);
  }
  if (typeof text === "string") texts.set(file.fileId, text);
  heard.set(file.fileId, ++heardAt);
  write([...read().filter((f) => f.fileId !== file.fileId), file]);
}

/** The app keeps `fileId` until `until` (`file.hold`'s answer). */
export function heldUntil(fileId: string, until: number): void {
  heard.set(fileId, ++heardAt);
  update(fileId, (f) => ({ ...f, where: { at: "app", until } }));
}

/** The file routed to `plan`'s `step` in `kind`'s `field`, wherever it is now: what that step says of it. */
export function waitingFile(
  kind: string,
  field: string,
  plan: string,
  step: string,
): HandedFile | null {
  return (
    read().find(
      (f) => f.kind === kind && f.field === field && f.plan === plan && f.step === step,
    ) ?? null
  );
}

/** Offer the file the app holds for `plan`'s `step` to its page: that step's own button opened it. */
export function armFile(kind: string, field: string, plan: string, step: string): boolean {
  const file = waitingFile(kind, field, plan, step);
  if (!file || file.where.at !== "app") return false;
  armed.add(file.fileId);
  for (const listener of listeners) listener();
  return true;
}

/** The file a page for `kind`'s `field` may take: one the app holds and its step's button offered. */
export function heldFile(kind: string, field: string): HandedFile | null {
  const file = read().find((f) => f.kind === kind && f.field === field);
  return file && file.where.at === "app" && armed.has(file.fileId) ? file : null;
}

/**
 * The file's text, from this page's memory or read again from the app
 * (`file.get`, after a reload); null where the app holds it no longer, cannot
 * say, or the bytes are not UTF-8 text.
 */
export async function readFile(file: HandedFile): Promise<string | null> {
  const known = texts.get(file.fileId);
  if (known !== undefined) return known;
  if (file.where.at !== "app" || !hasDesktop("file.get")) return null;
  try {
    const got = await invokeDesktop("file.get", { fileId: file.fileId });
    const text = fileText(got.data);
    if (text !== null) texts.set(file.fileId, text);
    return text;
  } catch {
    return null;
  }
}

/** A page put `file` on its field: said for the step's report, and it is offered no more. */
export function fileFilled(file: HandedFile): void {
  noteFile(file.scopeId, "attached", file.name);
  // TOLD ONLY WHEN IT WAS OFFERED: a page filling a file as it hears one arrive
  // is itself a listener, and must not hear its own fill.
  if (armed.delete(file.fileId)) for (const listener of listeners) listener();
}

/** Whether this tab still holds `file`: not saved, and not let go. */
export function holds(file: HandedFile): boolean {
  return read().some((f) => f.fileId === file.fileId);
}

/** `file`'s page saved it: the app drops its copy, and this tab lets it go. */
export function fileSaved(file: HandedFile): void {
  if (!holds(file)) return;
  void invokeDesktop("file.taken", { fileId: file.fileId }).catch(() => {});
  update(file.fileId, () => null);
}

/** Let go of `file` unsaved: the app lets its held copy go when its hold ends. */
export function letGo(file: HandedFile): void {
  if (!holds(file)) return;
  noteFile(file.scopeId, "downloaded", file.name);
  update(file.fileId, () => null);
}

/** Let go of every file held for `plan`: the person stopped it. */
export function letGoPlan(plan: string): void {
  for (const f of read().filter((f) => f.plan === plan)) letGo(f);
}

/** Let go of every file but those held for `plan` in `conversation` (null: none). */
export function keepFilesOf(conversation: string | null, plan: string | null): void {
  for (const f of read().filter((f) => f.conversation !== conversation || f.plan !== plan)) {
    letGo(f);
  }
}

/** The files routed in `conversation`, wherever they are: what a question reports of them. */
export function filesOf(conversation: string): readonly HandedFile[] {
  return read().filter((f) => f.conversation === conversation);
}

/**
 * The app's own list of what it holds (`file.list`), asked for when the count
 * of what this page had heard was `asked`: a routed file it still holds keeps
 * its time, and one it holds no more went to Downloads unseen (released while
 * this page was away), unless this page routed it or heard its hold after the
 * list was asked for, which the list could not show.
 */
export function syncHeld(files: readonly HeldFile[], asked: number): void {
  const held = new Map(files.map((f) => [f.fileId, f]));
  let moved = false;
  const next = read().map((f): HandedFile => {
    if (f.where.at !== "app") return f;
    const now = held.get(f.fileId);
    if (!now && (heard.get(f.fileId) ?? 0) > asked) return f;
    moved = true;
    return now
      ? { ...f, where: { at: "app", until: now.until } }
      : { ...f, where: { at: "downloads" } };
  });
  if (moved) write(next);
}

/** Ask the app what it holds now, where it can say (`file.list`). */
export async function readHeld(): Promise<void> {
  if (!hasDesktop("file.list")) return;
  const asked = heardAt;
  waitOnList();
  try {
    const { files } = await invokeDesktop("file.list", {});
    syncHeld(files, asked);
  } catch {
    // THE APP COULD NOT SAY: what this tab last knew stands.
  }
  settleHeldList();
}

/** Start the wait on the app's list, once, where the app has one. */
function waitOnList(): void {
  if (listed || listWait !== undefined || !hasDesktop("file.list")) return;
  listWait = window.setTimeout(settleHeldList, LIST_WAIT_MS);
}

/**
 * What this tab routes is final from now, heard by every listener once: the
 * app answered its list, its wait ran out, or nothing will ask it (the
 * frame's desktop half could not load).
 */
export function settleHeldList(): void {
  window.clearTimeout(listWait);
  if (listed) return;
  listed = true;
  for (const listener of listeners) listener();
}

/**
 * Hear what this tab routes change, as [onHandedFile] does, starting the wait
 * on the app's list: a page that asks whether no file is final gets its
 * answer within the wait, whoever asks the app.
 */
export function onHeldList(listener: () => void): () => void {
  waitOnList();
  return onHandedFile(listener);
}

/**
 * Whether what this tab routes is final: the app answered what it holds
 * since this page started, or cannot be asked. Before that, a step with no
 * file routed may yet learn of one.
 */
export function heldListed(): boolean {
  return listed || !hasDesktop("file.list");
}

/** The app let a file go (`file.released`): taken, or left to the copy in Downloads. */
export function fileReleased({ fileId, reason }: EventPayloads["file.released"]): void {
  update(fileId, (f) => (reason === "taken" ? null : { ...f, where: { at: "downloads" } }));
}

/** Hear a file routed, offered, moved, saved or let go; returns the function that stops listening. */
export function onHandedFile(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** When a file the app just handed over is held until, before it answers `file.hold`. */
export function untilTaken(now = Date.now()): number {
  return now + FILE_TAKE_MS;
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

/** Test seam: a reload of this tab, which keeps the routes and forgets what memory held. */
export function reloadHandoffForTest(): void {
  armed.clear();
  texts.clear();
  heard.clear();
  listed = false;
  window.clearTimeout(listWait);
  listWait = undefined;
  cache = null;
}

/** Test seam: nothing routed, offered or read, nobody listening. */
export function resetHandoffForTest(): void {
  armed.clear();
  texts.clear();
  heard.clear();
  listed = false;
  window.clearTimeout(listWait);
  listWait = undefined;
  listeners.clear();
  cache = null;
  try {
    sessionStorage.removeItem(STORAGE_KEYS.desktopFiles);
  } catch {
    // A blocked store holds nothing to clear.
  }
}
