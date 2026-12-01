/**
 * The plan steps this tab started in the desktop app's browser, by the scope
 * the app gave each (`browser.begin`): where a file the step downloads goes,
 * and the names of the files put there since the tab last reported.
 *
 * KEPT IN SESSION STORAGE, which a reload of this tab keeps and no other tab
 * reads: a file the app hands this dashboard is routed by its scope, and a
 * scope this tab never started is not this tab's to take a file for.
 */

import { STORAGE_KEYS } from "~/lib/storage.ts";

/** The setup form field a step's download goes on, and the page it is on. */
export interface StepUpload {
  field: string;
  path: string[];
  query: Record<string, string>;
}

/** One step's scope, as the tab that started it holds it. */
export interface BrowserStepScope {
  scopeId: string;
  /** The Ask Crewlet turn working the step, "" until the engine names it. */
  turn: string;
  /** The integration whose setup form the step's file goes on. */
  kind: string;
  /** Where a downloaded file goes, null for a step that yields none. */
  upload: StepUpload | null;
  /** Names of files put on the form since the last report, never their bytes. */
  attached: string[];
  /** Names of files no field took, which the app saves to the person's Downloads. */
  downloaded: string[];
}

type Scopes = Record<string, BrowserStepScope>;

const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every((x) => typeof x === "string");

function uploadOf(v: unknown): StepUpload | null | undefined {
  if (v === null) return null;
  const u = v as Partial<StepUpload> | undefined;
  if (
    typeof u?.field !== "string" ||
    !strings(u.path) ||
    typeof u.query !== "object" ||
    u.query === null ||
    !Object.values(u.query).every((x) => typeof x === "string")
  ) {
    return undefined;
  }
  return { field: u.field, path: u.path, query: u.query };
}

/** STORAGE IS UNTRUSTED INPUT: anything but a map of well-formed scopes is none. */
function read(): Scopes {
  try {
    const raw: unknown = JSON.parse(sessionStorage.getItem(STORAGE_KEYS.desktopScopes) ?? "{}");
    if (typeof raw !== "object" || raw === null) return {};
    const out: Scopes = {};
    for (const [id, v] of Object.entries(raw as Record<string, unknown>)) {
      const s = v as Partial<BrowserStepScope>;
      const upload = uploadOf(s.upload);
      if (
        typeof s.turn === "string" &&
        typeof s.kind === "string" &&
        upload !== undefined &&
        strings(s.attached) &&
        strings(s.downloaded)
      ) {
        out[id] = {
          scopeId: id,
          turn: s.turn,
          kind: s.kind,
          upload,
          attached: s.attached,
          downloaded: s.downloaded,
        };
      }
    }
    return out;
  } catch {
    return {};
  }
}

function write(scopes: Scopes): void {
  try {
    sessionStorage.setItem(STORAGE_KEYS.desktopScopes, JSON.stringify(scopes));
  } catch {
    // A blocked store: the scope lives for this page only.
  }
}

/** Hold a step this tab started. */
export function holdScope(scope: Omit<BrowserStepScope, "turn" | "attached" | "downloaded">): void {
  write({ ...read(), [scope.scopeId]: { ...scope, turn: "", attached: [], downloaded: [] } });
}

/** Name the turn working the step held under `scopeId`. */
export function bindTurn(scopeId: string, turn: string): void {
  const scopes = read();
  const s = scopes[scopeId];
  if (!s) return;
  s.turn = turn;
  write(scopes);
}

/** The scopes this tab holds for `turn`. */
export function scopesOfTurn(turn: string): string[] {
  return Object.values(read())
    .filter((s) => s.turn === turn)
    .map((s) => s.scopeId);
}

/** The step this tab started under `scopeId`, or null for one it did not. */
export function scopeOf(scopeId: string): BrowserStepScope | null {
  return read()[scopeId] ?? null;
}

/** Let go of a step whose scope is over. */
export function releaseScope(scopeId: string): void {
  const scopes = read();
  delete scopes[scopeId];
  write(scopes);
}

/** Note a file put on the step's form (`attached`) or left for Downloads, by its name alone. */
export function noteFile(scopeId: string, list: "attached" | "downloaded", name: string): void {
  const scopes = read();
  const s = scopes[scopeId];
  if (!s) return;
  s[list] = [...s[list], name];
  write(scopes);
}

/** The names noted since the last report, which the report now carries. */
export function takeFiles(scopeId: string): { attached: string[]; downloaded: string[] } {
  const scopes = read();
  const s = scopes[scopeId];
  if (!s) return { attached: [], downloaded: [] };
  const taken = { attached: s.attached, downloaded: s.downloaded };
  s.attached = [];
  s.downloaded = [];
  write(scopes);
  return taken;
}
