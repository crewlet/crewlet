/**
 * How agents' email stands, as the engine answers it (`email_status`), and what the page of
 * email knows of it by name: a mail server's tests, its door, and the limits of the settings
 * that the page writes.
 *
 * Each is a COPY of something the engine owns, held to the engine's in both directions: the
 * names by `internal/engine`'s `TestTheEmailPageDrawsEveryTestAndState`, the shapes by
 * `internal/api`'s `email_client_test.go`, the limits by `internal/config`'s.
 */

/** A mail server's tests, in the order the engine asks them. */
export type EmailTestName =
  | "builds"
  | "settings"
  | "check_model"
  | "check_second_model"
  | "address"
  | "dns"
  | "reverse_name"
  | "out_25"
  | "boxes_25"
  | "other_boxes_25"
  | "port"
  | "lock"
  | "memory"
  | "room";

/** The tests that keep no door shut: their no holds back what agents write, and nothing else. */
export const EMAIL_OUT_TESTS = [
  "dns",
  "reverse_name",
  "out_25",
] as const satisfies readonly EmailTestName[];

/** The test that the others but `boxes_25` wait for, until it has answered and not with a no. */
export const EMAIL_ADDRESS_TEST = "address";

/** What a test answers (`coord.MailAnswer`). */
export type EmailAnswer = "yes" | "no" | "cant_tell";

/** How a mail server's door stands (`coord.MailState`). */
export type EmailDoor = "off" | "shut" | "open";

/**
 * The two reasons for having no email that the page has a control for. It draws every other
 * in the engine's own words.
 */
export const EMAIL_OFF_SWITCH = "switch";
export const EMAIL_OFF_STOPPED = "stopped";

/** The entry for the DNS that is advice: email works without it (`mailready.TestCAA`). */
export const EMAIL_ADVICE_ENTRY = "caa";

/** The entry that is made where the server is rented (`mailready.TestReverse`). */
export const EMAIL_REVERSE_ENTRY = "reverse_name";

/** Whether the company's agents have email, why not, and how each server stands. */
export interface EmailStatusAnswer {
  /** The switch in the settings, and whether there is email at this moment. */
  enabled: boolean;
  on: boolean;
  off: EmailOff[];
  stop: EmailStop | null;
  /** Absent while the settings name none. */
  domain?: string;
  /** Empty without a domain, and until the node that answered has read the key. */
  entries: EmailEntry[];
  systems: EmailSystem[];
  /** Null while the settings have email off. */
  way_in: EmailWayIn | null;
  /** Empty while the settings have email off, and null where nobody can read them now. */
  budgets: EmailBudget[] | null;
  nodes: EmailNode[];
}

/** One reason why there is no email. */
interface EmailOff {
  why: string;
  said: string;
  do?: string;
}

/** The stop that stands, with the version that lifts it. */
export interface EmailStop {
  by: string;
  by_kind: string;
  operator_id?: string;
  reason: string;
  at: string;
  version: number;
}

/** An entry that the company's email needs in the DNS, and whether it stands. */
export interface EmailEntry {
  /** Which kind it is: the entries of one kind have one answer. */
  test: string;
  type: string;
  name: string;
  /** Absent where nobody here knows it: its answer says where to find it. */
  value?: string;
  /** A long value in its pieces, for a form that takes no longer one. */
  split?: string[];
  answer: EmailAnswer;
  said: string;
}

/** A system that the settings list, with the address it writes to: a credential. */
export interface EmailSystem {
  name: string;
  from: string;
  agent: string;
  address?: string;
}

/** Whether a mail server outside was seen to get in. */
export interface EmailWayIn {
  answer: EmailAnswer;
  last?: string;
  said: string;
  do?: string;
}

/** What one more email hears of a limit (`email.May`): it goes, it waits, or it is refused. */
export type EmailMay = "yes" | "later" | "no";

/** How much of one limit on emails is used up. */
export interface EmailRoom {
  used: number;
  /** Kept for answers still to come. */
  held: number;
  limit: number;
  left: number;
  state: "ok" | "near" | "refusing";
  may: EmailMay;
  /**
   * When there is room again. Absent while there is, and where only places kept for answers fill
   * the limit: nobody knows when that ends.
   */
  until?: string;
}

/** One window of a budget: the company's, or an agent's. */
export interface EmailBudget extends EmailRoom {
  agent?: string;
  counts: "received" | "sent";
  period: "day" | "week" | "month";
  resets_at: string;
  /** The half that writers no agent has answered yet have together. */
  new: EmailRoom;
  /** Absent for the limit of a young mail domain, which no setting raises. */
  setting?: string;
}

/** One node's part in the company's email, as it says it. */
export interface EmailNode {
  node: string;
  /** Whether it can be a mail server, by its role. */
  server: boolean;
  /** Whether it has said anything of email yet. */
  said: boolean;
  carries: number;
  state: EmailDoor;
  since?: string;
  /** Whether it takes email at this moment: an open door alone doesn't say that. */
  takes: boolean;
  /** Whether what agents write leaves from it at this moment, which no test alone says. */
  sends: boolean;
  address?: string;
  tests: EmailTest[];
}

/** What one test of a server found. */
export interface EmailTest {
  /** One of [EmailTestName], or one that a later engine asks. */
  name: string;
  answer: EmailAnswer;
  said?: string;
  asked?: string;
}

/** The longest reason of a stop, in characters (`coord.MaxEmailStopReasonRunes`). */
export const EMAIL_STOP_REASON_MAX_RUNES = 500;

/** The longest `email.footer` and `email.checks.never_send`, in characters. */
export const EMAIL_FOOTER_MAX_RUNES = 1000;
export const EMAIL_NEVER_SEND_MAX_RUNES = 4000;

/** The port of a relay whose settings name none. */
export const EMAIL_RELAY_PORT = 587;

/**
 * The emails a day that a budget with no figure lets through: what the company receives and
 * sends, and what one agent sends. What one agent receives has no limit of its own.
 */
export const EMAIL_RECEIVED_A_DAY = 200;
export const EMAIL_SENT_A_DAY = 1000;
export const EMAIL_AGENT_SENT_A_DAY = 100;
