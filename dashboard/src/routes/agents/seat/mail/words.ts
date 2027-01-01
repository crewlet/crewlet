/**
 * An agent's emails in words: who is on the other side, how far each email got, and which
 * emails are one conversation. PURE, so each reading is held by a test.
 *
 * WHY AN EMAIL IS WHERE IT IS stands in the engine's own sentence (`EmailRow.said`), and no
 * list of the reasons is kept here: a rule that a newer engine adds is said as it says it.
 */

import type { EmailEncryption, EmailParty, EmailRow, EmailRowState } from "~/contract/email.ts";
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
        ? { word: `Answer overdue since ${fmtAt(row.answer_by, now)}`, tone: "warning" }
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
      return leaving(row, now);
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
 * How an email stands that its check let go. IT IS SENT ONLY ONCE SOMEBODY HAS TRIED: where a budget
 * or a limit is used up nobody does before its time, and why says so.
 */
function leaving(row: EmailRow, now: number): CameTo {
  // A TIME ALONE HOLDS NOTHING BACK: the first try has that of the next one while it still runs, and
  // an email that may leave at once is due by a clock that the reader's may be behind.
  const heldBack = row.tries > 1 || row.reason;
  const later = heldBack && row.due && Date.parse(row.due) > now ? fmtAt(row.due, now) : "";
  if (row.tries === 0) {
    return later
      ? { word: `Not sent before ${later}`, tone: "warning" }
      : { word: "Waits to leave", tone: "neutral" };
  }
  return later
    ? { word: `Next try ${later}`, tone: "warning" }
    : { word: "On its way", tone: "neutral" };
}

/** What a conversation came to: an answer that left is what its writer waited for. */
export function conversationCameTo(talk: Talk, now: number): CameTo {
  const { stands } = talk;
  if (stands.state === "delivered" && stands.kind === "answer") {
    return { word: "Answered", tone: "success" };
  }
  if (stands.state === "delivered" && stands.kind === "sentence") {
    return { word: "No answer came", tone: "warning" };
  }
  return cameTo(stands, now);
}

/** Why an email is where it is: the engine's sentence, else its own few words, else nothing. */
export const whyOf = (row: EmailRow): string => row.said ?? row.reason ?? "";

/**
 * What proves who wrote an email that came in, and what nothing shows of it, in the engine's words: why
 * one from a colleague's address counts as an outsider's, and that one may be a copy that somebody else
 * sent on. The agent's own needs no proof, and of an automatic reply and a notice the engine keeps
 * nothing about that.
 */
export function proofOf(row: EmailRow): string {
  if (row.kind !== "mail") return "";
  const { proof, doubt } = row.party;
  const proven = proof ? `Proven by ${proof}.` : "Nothing proves who wrote it.";
  return doubt ? `${proven} ${doubt}` : proven;
}

const LEFT: Record<EmailEncryption, string> = {
  to_server: "It was encrypted on its way to the other mail server.",
  to_relay: "It was encrypted on its way to your relay. Nobody here sees how it went on.",
  none: "It went in the clear: the other mail server offered no encryption that worked.",
};

/**
 * Whether an email of the agent's left encrypted, and how far anybody knows. Nothing where no mail server
 * has taken it yet, and for a word that only a newer engine knows.
 */
export const leftOf = (row: EmailRow): string => (row.encryption && LEFT[row.encryption]) ?? "";

/**
 * What a line is that is no letter, and "" for a letter. The engine keeps its kind, its time and its
 * conversation: nobody's address, no subject and no words.
 */
export function noteOf(row: EmailRow): string {
  if (row.kind === "automatic") return "An automatic reply";
  return row.kind === "returned" ? "A notice from a mail server" : "";
}

/** The conversation an email belongs to: its own for one that was refused, which has none. */
export const conversationOf = (row: EmailRow): string => row.thread ?? row.id;

/** One conversation, by those of its emails that a list holds. */
export interface Talk {
  id: string;
  /** Its newest email, which says when something happened last. */
  newest: EmailRow;
  /** Its newest letter, which says with whom it is and about what. */
  letter: EmailRow;
  /** The email that says how it stands. */
  stands: EmailRow;
}

/** The conversations of some emails, both the newest first. */
export function conversationsOf(rows: readonly EmailRow[]): Talk[] {
  const talks = new Map<string, EmailRow[]>();
  for (const row of rows) {
    const id = conversationOf(row);
    const known = talks.get(id);
    if (known) known.push(row);
    else talks.set(id, [row]);
  }
  return [...talks].map(([id, all]) => {
    const newest = all[0]!;
    const letter = all.find((row) => !noteOf(row)) ?? newest;
    return { id, newest, letter, stands: longestWaiting(all) ?? letter };
  });
}

/**
 * The email whose writer is the next to be owed an answer. ONE THAT CAME WHILE THE AGENT ANSWERED
 * ANOTHER still waits, although the answer is newer: no answer covers what its agent didn't have.
 */
function longestWaiting(rows: readonly EmailRow[]): EmailRow | undefined {
  const by = (row: EmailRow) => Date.parse(row.answer_by ?? "");
  return rows
    .filter((row) => row.answer_by)
    .reduce<EmailRow | undefined>(
      (first, row) => (first && by(first) <= by(row) ? first : row),
      undefined,
    );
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

/** Who is on the other side of an email, and whom Crewlet takes them for. */
export function sideOf(row: EmailRow, nameOf: (handle: string) => string): Side {
  const party: EmailParty = row.party;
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
        // ANYBODY WRITES ANY ADDRESS: where nothing proves it, who wrote may be nobody of that name.
        taken: row.out || party.proof ? "Outsider" : "Not proven",
        ownName: party.name ?? "",
        stranger: true,
      };
  }
}

/** Who wrote an email, as the line above it says it. */
export function headlineOf(row: EmailRow, agent: string, side: Side): string {
  switch (row.kind) {
    case "automatic":
    case "returned":
      return noteOf(row);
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
 * Whether what an email says is kept: nothing is of one that was refused, of an automatic reply and
 * of a notice.
 */
export const hasWords = (row: EmailRow): boolean => row.size > 0;

/** What stands in the place of words that aren't kept, "" where the email's reason says it already. */
export function wordless(row: EmailRow): string {
  if (noteOf(row)) return "";
  return row.kind === "sentence"
    ? "It is Crewlet's own sentence, which says that no answer came."
    : "Nothing is kept of what it says.";
}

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

/**
 * Whether a text is a whole address, as the engine reads one (`mailtext.ParseAddress`), so that a
 * slip is said beside the field and asked of nobody: letters, digits and the signs that need no
 * quotes, with single dots, before a domain of two names or more.
 */
export const isAddress = (text: string): boolean => text.length <= 254 && ADDRESS.test(text);

const ATOM = "[\\w!#$%&'*+/=?^`{|}~-]+";
const LABEL = "[a-z\\d](?:[a-z\\d-]{0,61}[a-z\\d])?";
const ADDRESS = new RegExp(`^${ATOM}(?:\\.${ATOM})*@(?:${LABEL}\\.)+(?!\\d+$)${LABEL}$`, "i");
