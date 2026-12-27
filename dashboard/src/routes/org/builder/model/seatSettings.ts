/**
 * The settings outside the chart that name a seat: whom an integration wakes
 * for what nobody owns, say.
 *
 * WHICH THEY ARE IS THE ENGINE'S TO SAY (`Derived.seat_settings`): a module
 * asks what it likes under names of its own, so nothing in the document tells
 * a setting that holds a handle from one that holds the same word. Whom each
 * names is read from the draft, which an edit may have moved.
 *
 * A setting is the company's one answer, or one each seat has of its own
 * (`per_seat`), so where an answer stands is a holder, the company or a seat,
 * and the path below it.
 */

import type { SeatSetting } from "~/protocol/index.ts";
import { allSeats, locate, updateSeatData, type Draft } from "./draft.ts";
import { getPath, isRecord, setPath, type JsonRecord } from "./json.ts";
import { COMPANY_KEY, type NodeKey } from "./keys.ts";

/** What a setting answers for "nobody", where it takes that: no seat may have it for a handle. */
export const NO_SEAT = "none";

/** One setting that names a seat now. */
export interface SeatNamed {
  readonly setting: SeatSetting;
  /** The seat whose own setting it is, or [COMPANY_KEY]. */
  readonly holder: NodeKey;
}

/** An answer moved from one seat to another, or taken away. */
export interface SeatSettingChange {
  readonly holder: NodeKey;
  readonly path: readonly string[];
  /** Which setting it is, for the review and a conflict. */
  readonly subject: string;
  readonly before?: string;
  /** Omitted to leave the setting without an answer. */
  readonly after?: string;
}

/** A setting by name: `Desk: Who gets a ticket nobody owns`. */
export function settingSubject(setting: SeatSetting): string {
  return `${setting.integration}: ${setting.label}`;
}

/** What the holder of an answer holds, or `undefined` when it is gone. */
function dataOf(draft: Draft, holder: NodeKey): unknown {
  if (holder === COMPANY_KEY) return draft.company;
  const found = locate(draft, holder);
  return found?.kind === "seat" ? found.node.data : undefined;
}

/** The handle written at a path below one holder's data, trimmed as the engine reads it. */
function handleAt(data: unknown, path: readonly string[]): string | undefined {
  const value = getPath(data, path);
  return typeof value === "string" && value.trim() !== "" ? value.trim() : undefined;
}

/** The handle written at a setting; `undefined` for none. */
export function seatSettingValue(
  draft: Draft,
  holder: NodeKey,
  path: readonly string[],
): string | undefined {
  return handleAt(dataOf(draft, holder), path);
}

/** Every setting of the draft that names a seat, by the handle it holds. */
export function settingsByHandle(draft: Draft): Map<string, SeatNamed[]> {
  const out = new Map<string, SeatNamed[]>();
  const add = (setting: SeatSetting, holder: NodeKey, data: unknown) => {
    const handle = handleAt(data, setting.path);
    if (handle !== undefined) out.set(handle, [...(out.get(handle) ?? []), { setting, holder }]);
  };
  for (const setting of draft.seatSettings) {
    if (!setting.per_seat) add(setting, COMPANY_KEY, draft.company);
    else for (const { seat } of allSeats(draft)) add(setting, seat.key, seat.data);
  }
  return out;
}

/** Every setting of the draft that names the seat of this handle. */
export function settingsNaming(draft: Draft, handle: string): readonly SeatNamed[] {
  return settingsByHandle(draft).get(handle) ?? [];
}

/**
 * The integration's own entry, `integrations.<name>`. AN ENTRY IS A CONNECTION,
 * NOT A CONTAINER: it is there because somebody connected the integration, so an
 * edit here writes one value inside one that stands and never makes or prunes it.
 */
const entryOf = (path: readonly string[]) => path.slice(0, 2);

/** Whether the integration a setting belongs to is still there. */
export function settingStands(draft: Draft, holder: NodeKey, path: readonly string[]): boolean {
  return isRecord(getPath(dataOf(draft, holder), entryOf(path)));
}

/** The draft with one setting answered, or left without an answer. */
export function withSeatSetting(
  draft: Draft,
  holder: NodeKey,
  path: readonly string[],
  handle: string | undefined,
): Draft {
  const write = <T extends JsonRecord>(data: T): T => {
    const entry = getPath(data, entryOf(path));
    if (!isRecord(entry)) return data;
    const written = setPath(entry, path.slice(entryOf(path).length), handle);
    return setPath(data, entryOf(path), written) as T;
  };
  return holder === COMPANY_KEY
    ? { ...draft, company: write(draft.company) }
    : updateSeatData(draft, holder, write);
}
