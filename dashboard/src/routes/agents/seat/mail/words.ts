/**
 * An agent's emails in words: who is on the other side, how far each email got, and which
 * emails are one conversation. PURE, so each reading is held by a test.
 *
 * WHY AN EMAIL IS WHERE IT IS stands in the engine's own sentence (`EmailRow.said`), and no
 * list of the reasons is kept here: a rule that a newer engine adds is said as it says it.
 */

import type { EmailParty, EmailRow, EmailRowState } from "~/contract/email.ts";
import { fmtAt } from "~/lib/format.ts";

/** A filter of the list, and the states it asks for: none is every state. */
export interface MailFilter {
  value: string;
  label: string;
  states: readonly EmailRowState[];
  /** What the list says where it holds none. */
  none: string;
}

/**
 * The list's filters. Two states stand under All alone, `closed` and `dropped`: nobody waits
 * for such an email any more, and nobody refused it.
 */
export const MAIL_FILTERS = [
  { value: "all", label: "All", states: [], none: "No email" },
  {
    value: "waiting",
    label: "Waiting",
    states: ["checked", "accepted", "handed", "checking", "rewrite", "waiting"],
    none: "Nothing waits",
  },
  { value: "answered", label: "Answered", states: ["answered"], none: "Nothing was answered yet" },
  {
    value: "refused",
    label: "Refused",
    states: ["refused", "held", "stopped"],
    none: "Nothing was refused",
  },
  {
    value: "sent",
    label: "Sent",
    states: ["delivered", "undelivered", "unsure"],
    none: "Nothing was sent yet",
  },
] as const satisfies readonly MailFilter[];

/** The filter an address names, All for one that is none. */
export function filterOf(value: string): MailFilter {
  return MAIL_FILTERS.find((f) => f.value === value) ?? MAIL_FILTERS[0];
}

/** How far an email got, as a tag says it. */
export interface CameTo {
  word: string;
  tone: "success" | "warning" | "danger" | "neutral";
}

/** How far one email got. */
export function cameTo(row: EmailRow, now: number): CameTo {
  switch (row.state) {
    case "refused":
      return { word: "Refused", tone: "neutral" };
    case "held":
      return { word: "Held back", tone: "warning" };
    case "checked":
      return { word: "Not taken yet", tone: "neutral" };
    case "accepted":
    case "handed":
      if (!row.answer_by) {
        return {
          word: row.state === "handed" ? "With the agent" : "Not read yet",
          tone: "neutral",
        };
      }
      return row.late
        ? { word: `Should be answered since ${fmtAt(row.answer_by, now)}`, tone: "warning" }
        : { word: `Waits for an answer until ${fmtAt(row.answer_by, now)}`, tone: "neutral" };
    case "answered":
      return { word: "Answered", tone: "success" };
    case "closed":
      return { word: "Closed", tone: "neutral" };
    case "checking":
      return { word: "Being checked", tone: "neutral" };
    case "rewrite":
      return { word: "Needs other words", tone: "warning" };
    case "stopped":
      return { word: "Not sent", tone: "warning" };
    case "waiting":
      return { word: "On its way", tone: "neutral" };
    case "delivered":
      return { word: "Sent", tone: "success" };
    case "undelivered":
      return { word: "Didn't arrive", tone: "danger" };
    case "unsure":
      return { word: "May not have arrived", tone: "warning" };
    case "dropped":
      return { word: "Not sent", tone: "neutral" };
    default:
      return { word: unknownState(row.state), tone: "neutral" };
  }
}

/** A state that a newer engine has, as it writes it. */
const unknownState = (state: never): string => String(state);

/**
 * What a conversation came to, by the newest email of it that the list holds: an answer that
 * left is what its writer waited for.
 */
export function conversationCameTo(newest: EmailRow, now: number): CameTo {
  if (newest.state === "delivered" && newest.kind === "answer") {
    return { word: "Answered", tone: "success" };
  }
  if (newest.state === "delivered" && newest.kind === "sentence") {
    return { word: "No answer came", tone: "warning" };
  }
  return cameTo(newest, now);
}

/** Why an email is where it is: the engine's sentence, else its own few words, else nothing. */
export const whyOf = (row: EmailRow): string => row.said ?? row.reason ?? "";

/** What proves who wrote an email that came in: the agent's own needs no proof. */
export function proofOf(row: EmailRow): string {
  if (row.out) return "";
  return row.party.proof ? `Proven by ${row.party.proof}.` : "Nothing proves who wrote it.";
}

/** The conversation an email belongs to: its own for one that was refused, which has none. */
export const conversationOf = (row: EmailRow): string => row.thread ?? row.id;

/** The newest email of each conversation, in the order of rows that come newest first. */
export function conversationsOf(rows: readonly EmailRow[]): EmailRow[] {
  const seen = new Set<string>();
  return rows.filter((row) => {
    const key = conversationOf(row);
    return !seen.has(key) && !!seen.add(key);
  });
}

/** Somebody on the other side of an email. */
export interface Side {
  /** What a list calls them: a colleague's or a system's name, else their address. */
  name: string;
  address: string;
  /** Whom Crewlet takes them for, in a word. */
  taken: string;
  /** What they call themselves, where nothing proves it. */
  ownName: string;
  /** Whether they are nobody that the company knows. */
  stranger: boolean;
}

/** Who is on the other side, and whom Crewlet takes them for. */
export function sideOf(party: EmailParty, nameOf: (handle: string) => string): Side {
  const address = party.address ?? "";
  const seat = party.seat ?? "";
  const known = { address, ownName: "", stranger: false };
  switch (party.who) {
    case "person":
      return { ...known, name: seat ? nameOf(seat) : address, taken: "Colleague" };
    case "system":
      return { ...known, name: seat || address, taken: "Listed system" };
    case "site":
      return { ...known, name: seat || address, taken: "Site it signed up at" };
    default:
      return {
        name: address || "Unknown writer",
        address,
        // A RULE REFUSED IT BEFORE ANYBODY COULD TELL, so the address is only what the email says.
        taken: party.who === "outsider" ? "Outsider" : "Not proven",
        ownName: party.name ?? "",
        stranger: true,
      };
  }
}

/** Who wrote an email, as the line above it says it. */
export function headlineOf(row: EmailRow, agent: string, side: Side): string {
  switch (row.kind) {
    case "automatic":
      return `An automatic reply from ${side.name}`;
    case "returned":
      return "A notice from a mail server";
    case "answer":
      return `${agent} answered`;
    case "sentence":
      return "Crewlet wrote that there is no answer";
    case "first":
    case "colleague":
      return `${agent} wrote`;
    default:
      return `${side.name} wrote`;
  }
}

/**
 * Whether what an email says can be read: nothing is kept of the words of one that was refused,
 * of an automatic reply and of a notice.
 */
export const hasWords = (row: EmailRow): boolean => row.size > 0;

/** Whether an agent's turn can be about this email: it was handed to the agent, or told to it. */
export function mayHaveTurn(row: EmailRow): boolean {
  if (row.out) {
    return (
      row.rewrites > 0 ||
      ["rewrite", "stopped", "undelivered", "unsure", "dropped"].includes(row.state)
    );
  }
  return row.kind === "mail" && ["handed", "answered", "closed"].includes(row.state);
}

/** What an email's turn is found by, among all of its agent's. */
export const turnOrigin = (row: EmailRow): string => `email:${row.id}`;

/** How a conversation of email stands on a turn (`emailwake`'s key), and what is behind it. */
const THREAD_KEY = "email:";

/** The conversation of email that a turn's conversation key names, "" for any other. */
export const threadOfKey = (key: string): string =>
  key.startsWith(THREAD_KEY) ? key.slice(THREAD_KEY.length) : "";

/** Whether a text is a whole address, so that it is worth asking for. */
export const isAddress = (text: string): boolean => /^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/.test(text);
