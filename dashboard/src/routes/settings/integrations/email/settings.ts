/**
 * The `email:` block of the company's settings, as its page reads and writes it: each field by
 * its key, what a form writes of the ones that changed, and where the engine's refusal belongs.
 *
 * THE ENGINE JUDGES EVERY VALUE, in the check that each save makes first. A form asks here
 * only for what is missing before email can be on, which the settings take without until then.
 */

import {
  EMAIL_AGENT_SENT_A_DAY,
  EMAIL_RECEIVED_A_DAY,
  EMAIL_RELAY_PORT,
  EMAIL_SENT_A_DAY,
} from "~/contract/email.ts";
import { problemWords } from "~/lib/delegatedRules.ts";
import { REDACTED } from "~/lib/format.ts";
import type { SettingPlan } from "~/lib/useSettingWrite.ts";
import type { CompanyDocument, ConfigProblem } from "~/protocol/types.ts";

/** The calendar windows of a budget, the shortest first. */
export const EMAIL_PERIODS = ["day", "week", "month"] as const;
export type EmailPeriod = (typeof EMAIL_PERIODS)[number];

/** One direction of one budget, as the settings name it. */
export type BudgetWay = `${"budget" | "seat_budget"}.${"received" | "sent"}`;

/** A field of the block, by its key below `email`. */
export type EmailField =
  | "domain"
  | "server_name"
  | "outgoing_name"
  | "contact"
  | "postmaster"
  | "footer"
  | "checks.model"
  | "checks.second_model"
  | "checks.never_send"
  | "relay.host"
  | "relay.port"
  | "relay.username"
  | "relay.password"
  | `${BudgetWay}.${EmailPeriod}`;

/** What stands in the fields: an absent one is empty. */
export type EmailDraft = Readonly<Partial<Record<EmailField, string>>>;

/** What email can't be on without, in the order that its guide asks for it. */
export const EMAIL_NEEDS = [
  "domain",
  "server_name",
  "contact",
  "postmaster",
  "checks.model",
  "checks.second_model",
] as const satisfies readonly EmailField[];

/** Each budget's directions, with what holds where no figure is written, null for no limit. */
export const BUDGET_WAYS = [
  {
    way: "budget.received",
    title: "The company receives",
    unwritten: EMAIL_RECEIVED_A_DAY,
  },
  { way: "budget.sent", title: "The company sends", unwritten: EMAIL_SENT_A_DAY },
  { way: "seat_budget.received", title: "Each agent receives", unwritten: null },
  { way: "seat_budget.sent", title: "Each agent sends", unwritten: EMAIL_AGENT_SENT_A_DAY },
] as const satisfies readonly { way: BudgetWay; title: string; unwritten: number | null }[];

/** The fields that each of the page's forms has. */
export const EMAIL_FORMS = {
  setup: [
    "domain",
    "server_name",
    "contact",
    "postmaster",
    "checks.model",
    "checks.second_model",
    "footer",
  ],
  address: ["domain", "server_name", "outgoing_name", "contact", "postmaster", "footer"],
  checks: ["checks.model", "checks.second_model", "checks.never_send"],
  relay: ["relay.host", "relay.port", "relay.username", "relay.password"],
  budgets: BUDGET_WAYS.flatMap(({ way }) =>
    EMAIL_PERIODS.map((period): EmailField => `${way}.${period}`),
  ),
} as const satisfies Record<string, readonly EmailField[]>;
export type EmailForm = keyof typeof EMAIL_FORMS;

/** The block in the document, empty where it has none. */
export function emailOf(document: CompanyDocument | null | undefined): Record<string, unknown> {
  return mapping(document?.email) ?? {};
}

function mapping(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

/** What a field holds in the settings, as the text that its form shows. */
export function valueIn(email: Record<string, unknown>, field: EmailField): string {
  let at: unknown = email;
  for (const key of field.split(".")) at = mapping(at)?.[key];
  return typeof at === "string" ? at : typeof at === "number" && at !== 0 ? String(at) : "";
}

export function draftFrom(email: Record<string, unknown>, form: EmailForm): EmailDraft {
  return Object.fromEntries(EMAIL_FORMS[form].map((field) => [field, valueIn(email, field)]));
}

/** What email can't be on without and the settings don't have, each as a sentence names it. */
export function lackingIn(email: Record<string, unknown>): string[] {
  return EMAIL_NEEDS.filter((field) => valueIn(email, field) === "").map((f) => NEED_NAMES[f]);
}

const NEED_NAMES: Record<(typeof EMAIL_NEEDS)[number], string> = {
  domain: "the domain",
  server_name: "the mail server’s name",
  contact: "the contact",
  postmaster: "the postmaster",
  "checks.model": "the model that reads every email",
  "checks.second_model": "the model that has to agree",
};

/**
 * `draft` with another domain, and with the mail server's name behind it for as long as nobody
 * has written one of their own.
 */
export function withDomain(draft: EmailDraft, domain: string): EmailDraft {
  const behind = (name: string) => (name.trim() ? `mx.${name.trim()}` : "");
  const server = draft.server_name ?? "";
  const own = server !== "" && server !== behind(draft.domain ?? "");
  return { ...draft, domain, server_name: own ? server : behind(domain) };
}

const NUMBERS = new Set<EmailField>(["relay.port", ...EMAIL_FORMS.budgets]);

/** What a form can say itself before it asks the engine: what is missing, and what is no number. */
export function draftErrors(
  form: EmailForm,
  draft: EmailDraft,
): Partial<Record<EmailField, string>> {
  const errors: Partial<Record<EmailField, string>> = {};
  const has = (field: EmailField) => (draft[field] ?? "").trim() !== "";
  const ask = (field: EmailField, words: string) => {
    if (!has(field)) errors[field] = words;
  };
  if (form === "setup") for (const field of EMAIL_NEEDS) ask(field, MISSING[field]);
  if (form === "relay" && !namesNoRelay(draft)) {
    ask("relay.host", "Write the relay’s name.");
    ask("relay.username", "Write the user name of your account there.");
    ask("relay.password", "Write the password of that account.");
  }
  for (const field of EMAIL_FORMS[form])
    if (NUMBERS.has(field) && has(field) && !/^[1-9]\d*$/.test(typed(draft, field)))
      errors[field] = "Write a whole number from 1, or leave it empty.";
  return errors;
}

/**
 * Whether the relay's fields say that there is none. A password kept in the settings doesn't
 * speak against it: nobody can read it here, nor clear what they can't see.
 */
function namesNoRelay(draft: EmailDraft): boolean {
  return EMAIL_FORMS.relay.every((field) => {
    const text = typed(draft, field);
    return text === "" || (field === "relay.password" && text === REDACTED);
  });
}

const MISSING: Record<(typeof EMAIL_NEEDS)[number], string> = {
  domain: "Write the domain that your agents’ addresses end with.",
  server_name: "Write the mail server’s own name.",
  contact: "Write where somebody turns when an email went wrong.",
  postmaster: "Choose an agent.",
  "checks.model": "Choose the model that reads every email.",
  "checks.second_model": "Choose the model that has to agree.",
};

/** A field as it is written: without the space around it, and a number without its separators. */
function typed(draft: EmailDraft, field: EmailField): string {
  const text = (draft[field] ?? "").trim();
  return NUMBERS.has(field) ? text.replace(/[\s,_]/g, "") : text;
}

/** What each form's change is called in the history of the settings. */
const SUMMARIES: Record<EmailForm, string> = {
  setup: "Set up agents' email",
  address: "Change the address of agents' email",
  checks: "Change the checks of agents' email",
  relay: "Change the relay of agents' email",
  budgets: "Change the budgets of agents' email",
};

/**
 * The write of what changed in `form` since it was filled with `was`, null where nothing did.
 * A part that somebody else has changed since is a conflict, never written over.
 */
export function formPlan(form: EmailForm, was: EmailDraft, draft: EmailDraft): SettingPlan {
  return (document) => {
    const now = draftFrom(emailOf(document), form);
    const fields = EMAIL_FORMS[form];
    if (fields.some((field) => now[field] !== was[field])) return "conflict";
    const changed = fields.filter((field) => typed(draft, field) !== typed(was, field));
    if (changed.length === 0) return null;
    // A RELAY THAT NAMES NOTHING IS NONE, and is taken out whole.
    const patch =
      form === "relay" && namesNoRelay(draft) ? { relay: null } : patchOf(changed, draft);
    return { patch: { email: patch }, summary: SUMMARIES[form] };
  };
}

function patchOf(changed: readonly EmailField[], draft: EmailDraft): Record<string, unknown> {
  const patch: Record<string, unknown> = {};
  for (const field of changed) {
    const text = typed(draft, field);
    const keys = field.split(".");
    const last = keys.pop()!;
    let into = patch;
    for (const key of keys) into = into[key] = mapping(into[key]) ?? {};
    into[last] = text === "" ? null : NUMBERS.has(field) ? Number(text) : text;
  }
  return patch;
}

/** The write that turns email on or off. */
export function switchPlan(on: boolean): SettingPlan {
  return (document) =>
    (emailOf(document).enabled === true) === on
      ? null
      : {
          patch: { email: { enabled: on } },
          summary: on ? "Turn on agents' email" : "Turn off agents' email",
        };
}

/** Where a problem is, key by key: a path can't be taken apart, since a key may hold a dot. */
type Segments = NonNullable<ConfigProblem["segments"]>;

/** A problem that belongs to no field of the form: its words, and the setting it is about. */
export interface OtherProblem {
  at: Segments;
  words: string;
}

type Problem = Pick<ConfigProblem, "path" | "segments" | "kind" | "message" | "said">;

/** The engine's problems with a write, each at the field of `form` that it is about. */
export function placeProblems(
  problems: readonly Problem[],
  form?: EmailForm,
): { fields: Partial<Record<EmailField, string>>; rest: OtherProblem[] } {
  const fields: Partial<Record<EmailField, string>> = {};
  const rest: OtherProblem[] = [];
  const mine = new Set<string>(form ? EMAIL_FORMS[form] : []);
  for (const problem of problems) {
    const words = sentenceOf(problem);
    const at = problem.segments ?? [];
    const key = at[0] === "email" ? at.slice(1).join(".") : "";
    if (!mine.has(key)) rest.push({ at, words });
    else {
      const field = key as EmailField;
      fields[field] = fields[field] ? `${fields[field]} ${words}` : words;
    }
  }
  return { fields, rest };
}

/**
 * A problem's own sentence. The engine's line names the setting and the kind of the mistake
 * before it, and where it is drawn says both.
 */
function sentenceOf(problem: Problem): string {
  const line = problemWords(problem);
  const known = !problem.said && problem.path !== "" && problem.kind !== "invalid";
  const words = known ? line.slice(line.indexOf(": ") + 2) : line;
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** What holds in one direction of a budget, in words. */
export function limitWords(
  email: Record<string, unknown>,
  { way, unwritten }: { way: BudgetWay; unwritten: number | null },
): string {
  const written = EMAIL_PERIODS.flatMap((period) => {
    const figure = valueIn(email, `${way}.${period}`);
    return figure ? [`${Number(figure).toLocaleString()} a ${period}`] : [];
  });
  if (written.length > 0) return written.join(", ");
  return unwritten === null ? "No limit" : `${unwritten.toLocaleString()} a day`;
}

/** The relay in one line, "" where email leaves by itself. */
export function relayWords(email: Record<string, unknown>): string {
  const host = valueIn(email, "relay.host");
  return host && `${host}, port ${valueIn(email, "relay.port") || EMAIL_RELAY_PORT}`;
}
