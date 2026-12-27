/**
 * The changes put together on a node's settings page as Ask Crewlet reads them
 * and adds to them (`useAssistantDraft`, from `NodeSettings.tsx`).
 *
 * A FIELD HOLDS WHAT ITS PANEL OPENS ON: what the file is to give, and nothing
 * where it gives nothing. What the node runs with now is said beside it.
 *
 * IT SETS ONLY WHAT IT MAY PROPOSE ANYWHERE (`config.SettingRules`): no
 * credential, nothing that only a person may change, and no name of a
 * variable, whose value would show wherever the setting does. Set here, any of
 * them would be made in the name of the person who takes the changes up.
 */

import {
  refuse,
  said,
  type AssistantDraftSpec,
  type DraftFieldSpec,
  type DraftValue,
  type DraftWrite,
} from "~/app/assistant/draft.ts";
import type { NodeSetting, NodeSettingInForce, NodeSettings } from "~/contract/nodeSettings.ts";
import {
  heldBy,
  OPEN,
  PROCEDURE,
  rangeWords,
  readEntries,
  readText,
  settingKind,
  sizeText,
  stage,
  type Staged,
} from "~/lib/nodeSettingChange.ts";
import {
  defaultWords,
  fileGives,
  settingCounts,
  settingLabel,
  settingUnit,
  settingWords,
} from "~/lib/nodeSettings.ts";
import { carriesReference } from "~/lib/references.ts";

/** What Ask Crewlet is told of the settings themselves. */
const WHAT =
  "These are the settings in this node's own file: the changes not made yet first, then the " +
  "others on the page. An empty value isn't in the file.";

/** What it is told that it can do with them. */
export const NODE_SETTINGS_HELP =
  `${WHAT} Setting one to nothing takes it out. A value you set joins the changes on the page and ` +
  "changes nothing yet: the person makes them with Review changes, where the node checks them and " +
  "then restarts. You can't set credentials, name variables, or set what only a person may " +
  "change; say what to type. A setting that isn't listed can be proposed through the API.";

/** The settings of a node as its page draws them. */
interface Drawn {
  says: NodeSettings;
  settings: ReadonlyMap<string, NodeSetting>;
  inForce: ReadonlyMap<string, NodeSettingInForce>;
  /** The path of each one on the page now, in its order. */
  paths: readonly string[];
  /** Why nobody changes anything in the file, "" where they may. */
  closed: string;
}

export function nodeSettingsDraft(
  staged: Staged,
  write: DraftWrite<Staged>,
  page: Drawn,
): AssistantDraftSpec<Staged> {
  // THE CHANGES COME FIRST: what the page context has no room for is left out from the end.
  const paths = new Set([...Object.keys(staged), ...page.paths]);
  return {
    kind: "client",
    id: page.says.node,
    revision: page.says.tag,
    help: page.closed ? `${WHAT} None can be changed now: ${page.closed}` : NODE_SETTINGS_HELP,
    scope: `The settings of ${page.says.node} (not changed yet)`,
    value: staged,
    fields: [...paths].map((path) => fieldOf(path, staged, page)),
    write,
  };
}

function fieldOf(path: string, staged: Staged, page: Drawn): DraftFieldSpec<Staged> {
  const setting = page.settings.get(path);
  const inForce = page.inForce.get(path);
  const file = fileGives(page.says.settings, path);
  const label = settingLabel(path);
  const held = (now: Staged) => (Object.hasOwn(now, path) ? now[path] : file);
  const runs =
    (Object.hasOwn(staged, path) ? "Not made yet. " : "") + runsWith(path, setting, inForce);
  const field: DraftFieldSpec<Staged> = {
    path,
    label,
    read: (now) => typedAs(path, setting, held(now)),
    hint: runs,
    secret: setting?.secret,
  };
  if (!setting || page.closed) return field;
  const why = notAsked(setting, inForce, held(staged));
  if (why) return { ...field, hint: `${runs} ${why}` };
  return {
    ...field,
    hint: `${runs} ${takes(setting)}`.trim(),
    // A LIST IS DRAWN ENTRY BY ENTRY, which one line for all of it would undo.
    summary: hasEntries(setting)
      ? undefined
      : (text) => (text === "" ? defaultWords(path, inForce) : String(text)),
    write: (now, typed) => {
      const to = typeof typed === "string" ? readText(setting, typed) : readEntries(setting, typed);
      if (!to.ok) return refuse(said`${label}: ${to.error}`);
      const named = variables(held(now));
      if (variables(to.value).some((text) => !named.includes(text))) {
        return refuse(said`${label}: naming a variable is the person's to do.`);
      }
      return stage(now, path, to.value, file);
    },
  };
}

/** Whether a setting holds several texts: a list of them, or a map to them. */
const hasEntries = (setting: NodeSetting | undefined) => setting?.items === "string";

/** Why a setting isn't Ask Crewlet's to set, or undefined where it is. */
function notAsked(
  setting: NodeSetting,
  inForce: NodeSettingInForce | undefined,
  held: unknown,
): string | undefined {
  if (setting.class === PROCEDURE) return `It takes the steps of ${setting.how}.`;
  if (setting.class !== OPEN) return "Only a person changes it.";
  return heldBy(inForce, settingKind(setting, held));
}

/** What the node runs with, and what gives it where that isn't the file. */
function runsWith(
  path: string,
  setting: NodeSetting | undefined,
  inForce: NodeSettingInForce | undefined,
): string {
  if (!inForce) return "Not set now.";
  const now = setting?.secret ? "set" : settingWords(path, inForce.value);
  if (inForce.by) return `Now ${now}, given by ${inForce.by}.`;
  return inForce.from === "default" ? `Now ${now}, the default.` : `Now ${now}.`;
}

/** What a value of a setting has to be, "" for any text. */
function takes(setting: NodeSetting): string {
  if (setting.enum) {
    return `${hasEntries(setting) ? "Each is one" : "One"} of ${setting.enum.join(", ")}.`;
  }
  if (setting.type === "object") return "Each is written as name=value.";
  if (setting.type === "boolean") return "true or false.";
  const unit = settingUnit(setting.path);
  if (unit === "duration") return "A length of time, such as 90s, 30m or 12h.";
  if (setting.type !== "integer" && setting.type !== "number") return "";
  const range = rangeWords(setting);
  const of = settingCounts(setting.path);
  const amount = unit === "bytes" ? "A size, such as 10 GiB" : `A number${of && ` of ${of}`}`;
  return range === "" ? `${amount}.` : `${amount}: ${range}.`;
}

/** A value of a setting as its panel has it typed. */
function typedAs(path: string, setting: NodeSetting | undefined, value: unknown): DraftValue {
  if (hasEntries(setting)) return entriesOf(value);
  if (value === undefined || value === null) return "";
  if (typeof value === "object") return settingWords(path, value);
  return typeof value === "number" && settingUnit(path) === "bytes"
    ? sizeText(value)
    : String(value);
}

function entriesOf(value: unknown): readonly string[] {
  if (Array.isArray(value)) return value.map(String);
  return Object.entries(value ?? {}).map(([name, held]) => `${name}=${String(held)}`);
}

/** Every text in `value` that names a variable. */
function variables(value: unknown): string[] {
  if (typeof value === "string") return carriesReference(value) ? [value] : [];
  return typeof value === "object" && value !== null ? Object.values(value).flatMap(variables) : [];
}
