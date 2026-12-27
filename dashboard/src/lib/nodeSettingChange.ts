/**
 * Changing a node's settings: how each is typed, what is typed as a value, the
 * changes put together before they are made, and the merge patch they come to
 * (`PATCH /fleet/settings/{node}`).
 *
 * THE ENGINE JUDGES A VALUE. What is refused here is only what is no value at
 * all, such as a word for a number, and what is outside the bounds that the
 * engine's own answer gives.
 */

import { typedNumber, type DurationValue, durationSeconds, type KeyValueRow } from "@crewlethq/ui";
import type { Typed } from "~/components/SettingEditor.tsx";
import type {
  NodeSetting,
  NodeSettingInForce,
  NodeSettingMove,
  SETTING_CLASSES,
  SETTING_SOURCES,
  SETTING_TYPES,
} from "~/contract/nodeSettings.ts";
import {
  fileGives,
  goSeconds,
  SIZE_UNITS,
  settingUnit,
  settingWords,
  sizeIn,
} from "~/lib/nodeSettings.ts";
import { carriesReference, isWholeReference } from "~/lib/references.ts";
import { sameValue } from "~/protocol/equal.ts";

type SettingType = (typeof SETTING_TYPES)[number];
type SettingSource = (typeof SETTING_SOURCES)[number];

/** One that whoever may operate the node changes, and Ask Crewlet once a person says yes. */
export const OPEN: (typeof SETTING_CLASSES)[number] = "open";
/** One that nobody changes through Crewlet: it takes the steps of a page of the docs. */
export const PROCEDURE: (typeof SETTING_CLASSES)[number] = "procedure";

/** How a setting is typed. */
export type NodeSettingKind =
  | "switch"
  | "choice"
  | "number"
  | "size"
  | "duration"
  | "credential"
  | "text"
  | "choices"
  | "list"
  | "pairs";

/**
 * How `setting` is typed where the file holds `held`, or null for a list of
 * blocks, which is changed in the file itself. A VALUE THAT NAMES A VARIABLE
 * is typed as the text it is, whatever the setting takes: the file holds the
 * name, and what it stands for is the node's own.
 */
export function settingKind(setting: NodeSetting, held: unknown): NodeSettingKind | null {
  const type = setting.type as SettingType;
  if (type === "array" || type === "object") {
    if (setting.items !== "string") return null;
    if (type === "object") return "pairs";
    return setting.enum ? "choices" : "list";
  }
  if (setting.secret) return "credential";
  if (typeof held === "string" && carriesReference(held)) return "text";
  if (type === "boolean") return "switch";
  if (setting.enum) return "choice";
  if (type === "string") return settingUnit(setting.path) === "duration" ? "duration" : "text";
  return settingUnit(setting.path) === "bytes" ? "size" : "number";
}

/** Why a setting typed as `kind` isn't changed here, whoever asks, or undefined where it can be. */
export function heldBy(
  inForce: NodeSettingInForce | undefined,
  kind: NodeSettingKind | null | undefined,
): string | undefined {
  // IT WINS OVER THE FILE, where a change would do nothing.
  if (inForce?.from === ("flag" satisfies SettingSource)) {
    return `${inForce.by} on the command line that starts the node gives it, and wins over the file.`;
  }
  return kind ? undefined : "This list is changed by command, or in the file itself.";
}

/** What a field holds: a value for the file, null to take the setting out of it, or why it is neither. */
export type TypedSetting = Typed<unknown>;

const taken = (value: unknown): TypedSetting => ({ ok: true, value });
const refused = (error: string): TypedSetting => ({ ok: false, error });

/** The bounds of a setting as its field says them: "1 to 100", "1 GiB to 64 TiB"; "" where it has none. */
export function rangeWords(setting: NodeSetting): string {
  const { minimum, maximum } = setting;
  // A SIZE IS TYPED WITH ITS UNIT, every other number in the one beside its field.
  const say = (n: number) =>
    ["bytes", "port"].includes(settingUnit(setting.path))
      ? settingWords(setting.path, n)
      : n.toLocaleString();
  if (minimum !== null && maximum !== null) return `${say(minimum)} to ${say(maximum)}`;
  if (minimum !== null) return `${say(minimum)} or more`;
  return maximum === null ? "" : `${say(maximum)} or less`;
}

/** `n` as the value of `setting`, or why it takes no such number. */
function amount(setting: NodeSetting, n: number): TypedSetting {
  if (setting.type === "integer" && !Number.isInteger(n)) return refused("Type a whole number.");
  if (n < (setting.minimum ?? -Infinity) || n > (setting.maximum ?? Infinity)) {
    return refused(`It takes ${rangeWords(setting)}.`);
  }
  return taken(n);
}

export function readNumber(setting: NodeSetting, text: string): TypedSetting {
  if (text.trim() === "") return taken(null);
  const n = typedNumber(text);
  return n === null ? refused("Type a number.") : amount(setting, n);
}

const SIZE = /^(\d+(?:\.\d+)?)\s*(bytes?|b|kib|mib|gib|tib)?$/i;

/** A size as its field holds one, in digits that [readSize] reads whatever the reader's language. */
export function sizeText(bytes: number): string {
  const { count, unit } = sizeIn(bytes);
  return `${count} ${unit}`;
}

/** A size as a person types it, "10 GiB" or the bytes themselves. */
export function readSize(setting: NodeSetting, text: string): TypedSetting {
  const typed = text.trim();
  if (typed === "") return taken(null);
  const [, count, unit = ""] = SIZE.exec(typed) ?? [];
  if (count === undefined) return refused("Type a size, such as 10 GiB.");
  const size = SIZE_UNITS.find(([name]) => name.toLowerCase() === unit.toLowerCase())?.[1] ?? 1;
  return amount(setting, Math.round(Number(count) * size));
}

/** A length of time, as the file writes one: Go has no days. */
export function readLength(typed: DurationValue): TypedSetting {
  if (typed.amount.trim() === "") return taken(null);
  const seconds = durationSeconds(typed) ?? NaN;
  if (!(seconds >= 0)) return refused("Type a number.");
  if (seconds > 0 && seconds % 3600 === 0) return taken(`${seconds / 3600}h`);
  if (seconds > 0 && seconds % 60 === 0) return taken(`${seconds / 60}m`);
  return taken(`${seconds}s`);
}

/**
 * A text for `setting`, whatever that takes: one whose value named a variable
 * is typed over as the number or the switch it stands for.
 */
export function readText(setting: NodeSetting, text: string): TypedSetting {
  const typed = text.trim();
  if (typed === "") return taken(null);
  if (carriesReference(typed)) return taken(typed);
  if (setting.enum) return chosen(setting.enum, [typed]) ?? taken(typed);
  switch (setting.type as SettingType) {
    case "boolean":
      return typed === "true" || typed === "false"
        ? taken(typed === "true")
        : refused("Type true or false.");
    case "string":
      return settingUnit(setting.path) === "duration" && goSeconds(typed) === null
        ? refused("Type a length of time, such as 90s, 30m or 12h.")
        : taken(typed);
    default:
      return settingUnit(setting.path) === "bytes"
        ? readSize(setting, typed)
        : readNumber(setting, typed);
  }
}

/** Why `typed` holds one that isn't among the `choices`, or undefined where each is. */
function chosen(choices: readonly string[], typed: readonly string[]): TypedSetting | undefined {
  const stray = typed.find((one) => !choices.includes(one) && !carriesReference(one));
  return stray === undefined ? undefined : refused(`${stray} is none of ${choices.join(", ")}.`);
}

/**
 * A credential, which is named and never typed: what is typed here is on the
 * page and in the change, and what a variable holds is on the node alone.
 */
export function readCredential(text: string): TypedSetting {
  const typed = text.trim();
  if (typed === "") return taken(null);
  return isWholeReference(typed)
    ? taken(typed)
    : refused("Name the variable that holds it, such as ${NAME}, not the credential itself.");
}

export function readList(entries: readonly string[]): TypedSetting {
  return taken(entries.length === 0 ? null : [...entries]);
}

export function readPairs(rows: readonly KeyValueRow[]): TypedSetting {
  const pairs: Record<string, string> = {};
  for (const { key, value } of rows) {
    const name = key.trim();
    if (name === "" && value.trim() === "") continue;
    if (name === "") return refused(`Name the one set to ${value.trim()}.`);
    if (Object.hasOwn(pairs, name)) return refused(`${name} is there twice.`);
    pairs[name] = value.trim();
  }
  return taken(Object.keys(pairs).length === 0 ? null : pairs);
}

/** The entries of a list, or of a map as `name=value`, each written on its own. */
export function readEntries(setting: NodeSetting, entries: readonly string[]): TypedSetting {
  if (setting.type !== ("object" satisfies SettingType)) {
    return (setting.enum && chosen(setting.enum, entries)) ?? readList(entries);
  }
  const bare = entries.find((entry) => !entry.includes("="));
  if (bare !== undefined) return refused(`Write ${bare} as name=value.`);
  return readPairs(
    entries.map((entry, i) => {
      const at = entry.indexOf("=");
      return { id: String(i), key: entry.slice(0, at), value: entry.slice(at + 1) };
    }),
  );
}

const isBlock = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value);

/** Whether the file holds `value` already. A setting it doesn't give is undefined there, and null in a change. */
export const holds = (held: unknown, value: unknown) => sameValue(held ?? null, value ?? null);

/** The changes not made yet: what each setting is to hold, by its path, null for one to take out of the file. */
export type Staged = Readonly<Record<string, unknown>>;

/** `staged` with `value` for the setting at `path`, or without it where that is what the file holds already. */
export function stage(staged: Staged, path: string, value: unknown, held: unknown): Staged {
  const { [path]: _, ...rest } = staged;
  return holds(held, value) ? rest : { ...rest, [path]: value };
}

/**
 * The merge patch of the file's settings that `staged` comes to (RFC 7396). A
 * MAP IS MERGED INTO THE ONE THE FILE HOLDS, so an entry that is to go is
 * named with null. `file` is what the file says now.
 */
export function patchOf(
  staged: Staged,
  file: Record<string, unknown> | null,
): Record<string, unknown> {
  const patch: Record<string, unknown> = {};
  for (const [path, value] of Object.entries(staged)) {
    const names = path.split(".");
    const last = names.pop()!;
    let block = patch;
    for (const name of names) block = (block[name] ??= {}) as Record<string, unknown>;
    const held = fileGives(file, path);
    const gone = isBlock(value) && isBlock(held) ? Object.keys(held).map((key) => [key, null]) : [];
    block[last] = isBlock(value) ? { ...Object.fromEntries(gone), ...value } : value;
  }
  return patch;
}

/** What a change comes to for the browser that made it, at the node that serves its page. */
export type AddressAfter =
  | { readonly kind: "same" }
  /** The node is opened at `address` from then on, as `api.external_url` writes one. */
  | { readonly kind: "moved"; readonly address: string }
  /** It moves, and where to can't be told from here. */
  | { readonly kind: "unknown" };

/**
 * Where a browser at `here` finds a node that serves its page once `moves` are
 * made. `inForce` is what the node runs with now.
 */
export function addressAfter(
  moves: readonly NodeSettingMove[],
  inForce: readonly NodeSettingInForce[],
  here: URL,
): AddressAfter {
  const moved = (path: string) => moves.find((m) => m.path === path);
  const now = (path: string) => inForce.find((s) => s.path === path)?.value;
  const opened = moved("api.external_url");
  const was = addressOf(now("api.external_url"));
  if (opened && was !== null && new URL(was).origin === here.origin) {
    const address = addressOf(opened.after);
    if (address === was) return { kind: "same" };
    return address === null ? { kind: "unknown" } : { kind: "moved", address };
  }
  const port = moved("api.port");
  // THE BROWSER IS AT THE NODE'S OWN PORT, with nothing between them.
  if (port && String(now("api.port")) === portOf(here)) {
    if (typeof port.after !== "number" || port.after === 0) return { kind: "unknown" };
    const at = new URL(here.origin);
    at.port = String(port.after);
    return { kind: "moved", address: at.origin };
  }
  return moved("api.host") ? { kind: "unknown" } : { kind: "same" };
}

const portOf = (url: URL) => url.port || (url.protocol === "https:" ? "443" : "80");

/** An `api.external_url` as an address is put together from it, or null for what is none here: a variable, or nothing. */
function addressOf(value: unknown): string | null {
  if (typeof value !== "string" || carriesReference(value) || !URL.canParse(value)) return null;
  const { origin, pathname } = new URL(value);
  return origin + pathname.replace(/\/+$/, "");
}
