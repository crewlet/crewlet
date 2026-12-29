/**
 * The settings outside the chart that name a seat or a unit: whom an
 * integration wakes for what nobody owns, who is asked for an approval, which
 * agents a tool server reaches.
 *
 * WHICH THEY ARE IS THE ENGINE'S TO SAY (`Derived.seat_settings`): a module
 * asks what it likes under names of its own, so nothing in the document tells
 * a setting that holds a handle from one that holds the same word. Whom each
 * names is read from the draft, which an edit may have moved.
 *
 * A setting is the company's one answer, or one each seat has of its own
 * (`per_seat`), so where an answer stands is a holder, the company or a seat,
 * and the path below it. An answer is one name or a list of them, and both are
 * read and written here one name at a time.
 */

import type { SeatSetting } from "~/protocol/index.ts";
import { allSeats, handleOf, locate, unitByRef, updateSeatData, type Draft } from "./draft.ts";
import { getPath, isRecord, replacePath, setPath, type JsonRecord } from "./json.ts";
import { COMPANY_KEY, type NodeKey } from "./keys.ts";

/** What a setting answers for "nobody", where it takes that: no seat may have it for a handle. */
export const NO_SEAT = "none";

/** Where an answer is written below its holder. */
export type SettingPath = SeatSetting["path"];

/** One setting that names a seat or a unit now. */
export interface SeatNamed {
  readonly setting: SeatSetting;
  /** The seat whose own setting it is, or [COMPANY_KEY]. */
  readonly holder: NodeKey;
  /** Every name it holds, in its order. */
  readonly names: readonly string[];
}

/** One name of a setting replaced by another, or taken away. */
export interface SeatSettingChange {
  readonly holder: NodeKey;
  readonly path: Readonly<SettingPath>;
  /** Which setting it is, for the review and a conflict. */
  readonly subject: string;
  readonly before: string;
  /** Omitted to leave the setting without that name. */
  readonly after?: string;
}

/** A setting by name: `Desk: Who gets a ticket nobody owns`. */
export function settingSubject(setting: SeatSetting): string {
  return `${setting.subject}: ${setting.label}`;
}

/** What the holder of an answer holds, or `undefined` when it is gone. */
function dataOf(draft: Draft, holder: NodeKey): unknown {
  if (holder === COMPANY_KEY) return draft.company;
  const found = locate(draft, holder);
  return found?.kind === "seat" ? found.node.data : undefined;
}

/** The names written at a path below one holder's data, each once, trimmed as the engine reads them. */
function namesAt(data: unknown, path: Readonly<SettingPath>): readonly string[] {
  const value = getPath(data, path);
  const names = (Array.isArray(value) ? value : [value]).flatMap((name) =>
    typeof name === "string" && name.trim() !== "" ? [name.trim()] : [],
  );
  return [...new Set(names)];
}

/** The names written at a setting; none for one that is unanswered or gone. */
export function seatSettingNames(
  draft: Draft,
  holder: NodeKey,
  path: Readonly<SettingPath>,
): readonly string[] {
  return namesAt(dataOf(draft, holder), path);
}

/** Every answered setting of the draft. */
function answeredSettings(draft: Draft): SeatNamed[] {
  const out: SeatNamed[] = [];
  const add = (setting: SeatSetting, holder: NodeKey, data: unknown) => {
    const names = namesAt(data, setting.path);
    if (names.length > 0) out.push({ setting, holder, names });
  };
  for (const setting of draft.seatSettings) {
    if (!setting.per_seat) add(setting, COMPANY_KEY, draft.company);
    else for (const { seat } of allSeats(draft)) add(setting, seat.key, seat.data);
  }
  return out;
}

/** Every setting of the draft that names a seat, by the handles it holds. */
export function settingsByHandle(draft: Draft): Map<string, SeatNamed[]> {
  const out = new Map<string, SeatNamed[]>();
  for (const named of answeredSettings(draft)) {
    if (named.setting.holds === "unit") continue;
    for (const handle of named.names) {
      out.set(handle, [...(out.get(handle) ?? []), named]);
    }
  }
  return out;
}

/** Every setting of the draft that names the seat of this handle. */
export function settingsNaming(draft: Draft, handle: string): readonly SeatNamed[] {
  return settingsByHandle(draft).get(handle) ?? [];
}

/** Every name a setting holds for one unit, whichever way it is written. */
export function namesOfUnit(
  draft: Draft,
  unit: NodeKey,
): readonly { readonly named: SeatNamed; readonly name: string }[] {
  return answeredSettings(draft).flatMap((named) =>
    named.setting.holds !== "unit"
      ? []
      : named.names
          .filter((name) => unitByRef(draft, name)?.key === unit)
          .map((name) => ({ named, name })),
  );
}

/** A setting that names somebody a removal takes. */
export interface Loss extends SeatNamed {
  /** The names that go, in the setting's order. */
  readonly going: readonly string[];
  readonly staying: readonly string[];
  /**
   * How many of `going` somebody has to take over: what is missing to what the
   * setting needs. The rest go from it with nobody asked.
   */
  readonly asks: number;
}

/**
 * Every setting of `draft` that names a seat or a unit in `removed`, but for
 * the ones a removed seat has of its own.
 */
export function lossesOf(draft: Draft, removed: ReadonlySet<NodeKey>): Loss[] {
  // A handle two seats have, which the engine refuses, still names the one that stays.
  const left = new Set<string>();
  const leaving = new Set<string>();
  for (const { seat } of allSeats(draft)) {
    (removed.has(seat.key) ? leaving : left).add(handleOf(seat));
  }
  const goes = (setting: SeatSetting, name: string): boolean => {
    if (setting.holds !== "unit") return leaving.has(name) && !left.has(name);
    const unit = unitByRef(draft, name);
    return unit !== undefined && removed.has(unit.key);
  };
  return answeredSettings(draft).flatMap((named) => {
    const { setting, holder, names } = named;
    if (removed.has(holder)) return [];
    const going = names.filter((name) => goes(setting, name));
    if (going.length === 0) return [];
    const staying = names.filter((name) => !going.includes(name));
    // A single name is asked about even where it may go: it has one answer,
    // and which is better, somebody else or nobody, is the reader's to say.
    const missing = setting.list ? Math.max(0, setting.needs - staying.length) : 1;
    return [{ ...named, going, staying, asks: Math.min(going.length, missing) }];
  });
}

/**
 * Where the block a setting belongs to stands. A BLOCK IS A CHOICE, NOT A
 * CONTAINER: an integration's entry is there because somebody connected it, and
 * a tool server with an empty `access` reaches no agent where one without it
 * reaches every agent. So an edit writes one value inside a block that stands,
 * and never makes one or takes one away.
 */
const blockOf = (path: Readonly<SettingPath>): Readonly<SettingPath> =>
  path[0] === "integrations" ? path.slice(0, 2) : path.slice(0, -1);

/** Whether the block a setting belongs to is still there. */
export function settingStands(draft: Draft, holder: NodeKey, path: Readonly<SettingPath>): boolean {
  return isRecord(getPath(dataOf(draft, holder), blockOf(path)));
}

/** The draft with one name of a setting replaced, or taken away. */
export function withSeatSetting(
  draft: Draft,
  { holder, path, before, after }: Omit<SeatSettingChange, "subject">,
): Draft {
  const write = <T extends JsonRecord>(data: T): T => {
    const block = getPath(data, blockOf(path));
    if (!isRecord(block)) return data;
    const below = path.slice(blockOf(path).length).map(String);
    const was = getPath(block, below);
    const names = namesAt(data, path);
    const answer = !Array.isArray(was)
      ? after
      : names.flatMap((name) =>
          name !== before ? [name] : after === undefined || names.includes(after) ? [] : [after],
        );
    return replacePath(data, blockOf(path), setPath(block, below, answer));
  };
  return holder === COMPANY_KEY
    ? { ...draft, company: write(draft.company) }
    : updateSeatData(draft, holder, write);
}
