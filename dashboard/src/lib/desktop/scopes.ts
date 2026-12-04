/**
 * The plan steps this tab started in the desktop app's browser, by the scope
 * the app gave each (`browser.begin`): where a file the step downloads goes,
 * and the names of the files put there since the tab last reported.
 *
 * KEPT IN SESSION STORAGE, which a reload of this tab keeps and no other tab
 * reads: a file the app hands this dashboard is routed by its scope, and a
 * scope this tab never started is not this tab's to take a file for.
 *
 * A SCOPE THAT ENDED IS REMEMBERED, so a call the engine sends for it later is
 * answered as over (`unavailable`) here rather than run: an older app answers a
 * call in an ended scope `stale`, which the model reads as "read the page again".
 *
 * A SCOPE WHOSE REPORT NOBODY ANSWERED is noted with the frame that carried
 * the call, and the turn's next read decides it (ADR-0186): what nobody
 * answered may have landed and resumed the turn. The note is kept here so
 * that a reload's read decides it too.
 */

import { invokeDesktop } from "./desktop.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";

/** The slot a step's download is held for ([HandedFile]'s field), the page that takes it, and its plan step. */
export interface StepUpload {
  field: string;
  path: string[];
  query: Record<string, string>;
  plan: string;
  step: string;
}

/** One step's scope, as the tab that started it holds it. */
export interface BrowserStepScope {
  scopeId: string;
  /** The Ask Crewlet turn working the step, and its conversation, "" until the engine names it. */
  turn: string;
  conversation: string;
  /** The integration whose setup form the step's file goes on. */
  kind: string;
  /** Where a downloaded file goes, null for a step that yields none. */
  upload: StepUpload | null;
  /** Names of files put on their page's field since the last report, never their bytes. */
  attached: string[];
  /** Names of files held for the plan's upload step, not yet on its page. */
  ready: string[];
  /** Names of files no step takes, which the app saves to the person's Downloads. */
  downloaded: string[];
}

/** The lists a step's file names are kept in until its next report. */
export type FileList = "attached" | "ready" | "downloaded";

type Scopes = Record<string, BrowserStepScope>;

/** The steps this tab holds, the scopes it saw end, newest last, and the reports nobody answered. */
interface Stored {
  held: Scopes;
  ended: string[];
  /** A held scope whose report nobody answered, by id: the seq of the frame that carried the call. */
  unconfirmed: Record<string, number>;
}

/** A held scope whose report nobody answered, and the seq of the frame that carried the call. */
export interface UnconfirmedScope {
  scopeId: string;
  after: number;
}

/**
 * How many ended scopes a tab remembers: far more than the steps one session
 * works, since a late call only ever names a step its own turn was started in.
 */
const ENDED_MAX = 32;

const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every((x) => typeof x === "string");

function uploadOf(v: unknown): StepUpload | null | undefined {
  if (v === null) return null;
  const u = v as Partial<StepUpload> | undefined;
  if (
    typeof u?.field !== "string" ||
    typeof u.plan !== "string" ||
    typeof u.step !== "string" ||
    !strings(u.path) ||
    typeof u.query !== "object" ||
    u.query === null ||
    !Object.values(u.query).every((x) => typeof x === "string")
  ) {
    return undefined;
  }
  return { field: u.field, path: u.path, query: u.query, plan: u.plan, step: u.step };
}

/** STORAGE IS UNTRUSTED INPUT: anything but well-formed scopes is none. */
function read(): Stored {
  try {
    const raw: unknown = JSON.parse(sessionStorage.getItem(STORAGE_KEYS.desktopScopes) ?? "{}");
    if (typeof raw !== "object" || raw === null) return { held: {}, ended: [], unconfirmed: {} };
    const { held, ended, unconfirmed } = raw as {
      held?: unknown;
      ended?: unknown;
      unconfirmed?: unknown;
    };
    const scopes = typeof held === "object" && held !== null ? readHeld(held) : {};
    return {
      held: scopes,
      ended: strings(ended) ? ended.slice(-ENDED_MAX) : [],
      unconfirmed: readUnconfirmed(unconfirmed, scopes),
    };
  } catch {
    return { held: {}, ended: [], unconfirmed: {} };
  }
}

/** The notes of a stored map that are for a scope held, each a whole, non-negative seq. */
function readUnconfirmed(raw: unknown, held: Scopes): Record<string, number> {
  const out: Record<string, number> = {};
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return out;
  for (const [id, after] of Object.entries(raw as Record<string, unknown>)) {
    if (Object.hasOwn(held, id) && Number.isSafeInteger(after) && (after as number) >= 0) {
      out[id] = after as number;
    }
  }
  return out;
}

/** The well-formed scopes of a stored map. */
function readHeld(raw: object): Scopes {
  const out: Scopes = {};
  for (const [id, v] of Object.entries(raw as Record<string, unknown>)) {
    const s = v as Partial<BrowserStepScope>;
    const upload = uploadOf(s.upload);
    if (
      typeof s.turn === "string" &&
      typeof s.conversation === "string" &&
      typeof s.kind === "string" &&
      upload !== undefined &&
      strings(s.attached) &&
      strings(s.ready) &&
      strings(s.downloaded)
    ) {
      out[id] = {
        scopeId: id,
        turn: s.turn,
        conversation: s.conversation,
        kind: s.kind,
        upload,
        attached: s.attached,
        ready: s.ready,
        downloaded: s.downloaded,
      };
    }
  }
  return out;
}

function write(stored: Stored): void {
  try {
    sessionStorage.setItem(STORAGE_KEYS.desktopScopes, JSON.stringify(stored));
  } catch {
    // A blocked store: the scope lives for this page only.
  }
}

/** Hold a step this tab started. */
export function holdScope(scope: Omit<BrowserStepScope, "turn" | "conversation" | FileList>): void {
  const stored = read();
  stored.held[scope.scopeId] = {
    ...scope,
    turn: "",
    conversation: "",
    attached: [],
    ready: [],
    downloaded: [],
  };
  delete stored.unconfirmed[scope.scopeId];
  write(stored);
}

/** Name the turn working the step held under `scopeId`, and its conversation. */
export function bindTurn(scopeId: string, conversation: string, turn: string): void {
  const stored = read();
  const s = stored.held[scopeId];
  if (!s) return;
  s.turn = turn;
  s.conversation = conversation;
  write(stored);
}

/** The scopes this tab holds for `turn`. */
export function scopesOfTurn(turn: string): string[] {
  return Object.values(read().held)
    .filter((s) => s.turn === turn)
    .map((s) => s.scopeId);
}

/**
 * The scopes this tab holds bound to a turn other than `keep.turn`, or to a
 * conversation other than `keep.conversation` (null: to any).
 */
export function scopesBesides(keep: { turn: string } | { conversation: string | null }): string[] {
  return Object.values(read().held)
    .filter(
      (s) =>
        s.turn !== "" &&
        ("turn" in keep ? s.turn !== keep.turn : s.conversation !== keep.conversation),
    )
    .map((s) => s.scopeId);
}

/** The step this tab started under `scopeId`, or null for one it did not. */
export function scopeOf(scopeId: string): BrowserStepScope | null {
  return read().held[scopeId] ?? null;
}

/** Whether this tab saw the scope `scopeId` end. */
export function scopeEnded(scopeId: string): boolean {
  return read().ended.includes(scopeId);
}

/** Let go of a step whose scope is over, here and in any tab's later call for it. */
export function releaseScope(scopeId: string): void {
  const stored = read();
  delete stored.held[scopeId];
  delete stored.unconfirmed[scopeId];
  stored.ended = [...stored.ended.filter((id) => id !== scopeId), scopeId].slice(-ENDED_MAX);
  write(stored);
}

/**
 * Note that nobody answered the report of a call in the scope this tab holds
 * under `scopeId`, carried by the turn's frame `after`.
 */
export function noteUnconfirmed(scopeId: string, after: number): void {
  const stored = read();
  if (!stored.held[scopeId]) return;
  stored.unconfirmed[scopeId] = after;
  write(stored);
}

/** The scopes this tab holds for `turn` whose report nobody answered. */
export function unconfirmedOf(turn: string): UnconfirmedScope[] {
  const stored = read();
  return Object.entries(stored.unconfirmed)
    .filter(([id]) => stored.held[id]?.turn === turn)
    .map(([scopeId, after]) => ({ scopeId, after }));
}

/** The turn moved past the call noted for `scopeId`: the engine took it, and the step goes on. */
export function noteConfirmed(scopeId: string): void {
  const stored = read();
  if (!Object.hasOwn(stored.unconfirmed, scopeId)) return;
  delete stored.unconfirmed[scopeId];
  write(stored);
}

/**
 * End a step's scope in the app as well as here: the app's browser stops
 * working it, and a hand-off or a question still waiting there is cancelled.
 * A refusal (no app, a scope already over) leaves nothing more to end.
 */
export async function endScope(scopeId: string): Promise<void> {
  releaseScope(scopeId);
  try {
    await invokeDesktop("browser.end", { scopeId });
  } catch {
    // UNSUPPORTED, STALE OR ALREADY OVER: the scope is not this app's to end now.
  }
}

/**
 * Note a file by its name alone: put on its page's field (`attached`), held for
 * the upload step (`ready`), or left for Downloads. One file is on one list,
 * its latest.
 */
export function noteFile(scopeId: string, list: FileList, name: string): void {
  const stored = read();
  const s = stored.held[scopeId];
  if (!s) return;
  s.attached = s.attached.filter((n) => n !== name);
  s.ready = s.ready.filter((n) => n !== name);
  s.downloaded = s.downloaded.filter((n) => n !== name);
  s[list] = [...s[list], name];
  write(stored);
}

/** The names noted since the last report, which the report now carries. */
export function takeFiles(scopeId: string): Record<FileList, string[]> {
  const stored = read();
  const s = stored.held[scopeId];
  if (!s) return { attached: [], ready: [], downloaded: [] };
  const taken = { attached: s.attached, ready: s.ready, downloaded: s.downloaded };
  s.attached = [];
  s.ready = [];
  s.downloaded = [];
  write(stored);
  return taken;
}
