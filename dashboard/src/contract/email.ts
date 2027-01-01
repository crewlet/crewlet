/**
 * How agents' email stands, as the engine answers it (`email_status`), and what the page of
 * email knows of it by name: a mail server's tests, its door, and the limits of the settings
 * that the page writes. At the end the emails themselves, which an agent's own page shows.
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
  | "dns_answers"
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
  /** Whether what agents write leaves at this moment: read by one server and sent by one. */
  leaves: boolean;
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
  /** What to do where no server that runs can be a mail server. Absent where one can. */
  no_server?: string;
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
  /** Absent where nobody here knows it, and then `find` says where to find it. */
  value?: string;
  find?: string;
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
interface EmailWayIn {
  answer: EmailAnswer;
  last?: string;
  said: string;
  do?: string;
}

/** What one more email hears of a limit (`email.May`): it goes, it waits, or it is refused. */
type EmailMay = "yes" | "later" | "no";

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

/** Whose part of a limit it is: that of all outsiders, or of those no agent has answered yet. */
export type EmailShareOf = "outsiders" | "new";

/** What some of those who write may use of a limit together. */
interface EmailShare extends EmailRoom {
  of: EmailShareOf;
  /** Its part of the limit. */
  percent: number;
}

/** One window of a budget: the company's, or an agent's. */
export interface EmailBudget extends EmailRoom {
  agent?: string;
  counts: "received" | "sent";
  period: "day" | "week" | "month";
  resets_at: string;
  /** The largest first. */
  shares: EmailShare[];
  /** Absent for a limit that no setting raises, and then `low` says why it is as low as it is. */
  setting?: string;
  low?: string;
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
  /** Whether it works on the emails that were taken, which a shut door alone doesn't end. */
  works: boolean;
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

/** Whom Crewlet takes the other side of an email for (`email.Whos`). */
type EmailWho = "person" | "system" | "site" | "outsider";

/** What an email is (`email.Kinds`): the first three come in, the others go out. */
type EmailKind = "mail" | "automatic" | "returned" | "answer" | "sentence" | "first" | "colleague";

/** How far an email got (`email.States`): the first seven of one that came in. */
export type EmailRowState =
  | "refused"
  | "checked"
  | "accepted"
  | "held"
  | "handed"
  | "answered"
  | "closed"
  | "checking"
  | "rewrite"
  | "stopped"
  | "waiting"
  | "delivered"
  | "undelivered"
  | "unsure"
  | "dropped";

/**
 * How an email of the agent's went to the mail server that took it (`email.Encryptions`): encrypted to
 * the receiver's own or to the company's relay, or in the clear.
 */
export type EmailEncryption = "to_server" | "to_relay" | "none";

/** The other side of an email: whom Crewlet takes it for, and why. */
export interface EmailParty {
  /** Absent where a rule refused an email before anybody could tell. */
  who?: EmailWho;
  address?: string;
  /** What they call themselves, which nothing proves. */
  name?: string;
  /** A person's seat, a system's name, or the domain of a site. */
  seat?: string;
  proof?: string;
  /**
   * Why an outsider with the address of one of the company's people is one, and that nothing shows
   * that an outsider sent the email to the company, in sentences.
   */
  doubt?: string;
}

/** One email as a list shows it, without a word of its text. */
export interface EmailRow {
  id: string;
  /** The conversation it belongs to: one that was refused belongs to none. */
  thread?: string;
  answers?: string;
  agent: string;
  /** Whether the agent sent it. */
  out: boolean;
  kind: EmailKind;
  state: EmailRowState;
  /** Why it is in that state, in a word of the engine's, and in a sentence. */
  reason?: string;
  said?: string;
  /** What its refusal ended in, which its sender still has. */
  ref?: string;
  party: EmailParty;
  subject: string;
  at: string;
  due?: string;
  /**
   * When its writer has to have heard something, and whether that has passed. Absent where nothing
   * shows that they sent it to the company, since they were promised nothing.
   */
  answer_by?: string;
  late: boolean;
  tries: number;
  rewrites: number;
  /** Absent until a mail server took it, and where nobody can tell. */
  encryption?: EmailEncryption;
  size: number;
}

/** A page of emails, the newest first (`email_messages`). */
export interface EmailsAnswer {
  emails: EmailRow[];
  more: boolean;
  /** Where the next page begins, for `before`. */
  next?: string;
}

/** One email and what it says (`email_message`). */
export interface EmailMessageAnswer {
  email: EmailRow;
  /** Plain text, and empty of one whose words were not kept. */
  text: string;
  /** How many signs that nobody sees were taken out of an email that goes out. */
  unseen: number;
  /** What those say where they are letters. */
  unseen_text?: string;
  /** Who asked for an email that goes out, and for what. */
  order?: string;
  /** The turn of its agent in which an email that goes out was written, by the turn's id. */
  turn?: string;
  /** Whether there is one to download. */
  original: boolean;
}

/** What an erase would take (`POST /email/erase?dry_run=true`). */
export interface EmailEraseCheck {
  emails: number;
  /** Whether there are others beside them, which nobody counted. */
  more: boolean;
  /** To how many of them somebody still waits for an answer. */
  unanswered: number;
  /** Whose they are, by their handles. */
  agents: string[];
  oldest?: string;
  newest?: string;
}

/** What an erase did. */
export interface EmailEraseAnswer {
  erased: number;
  /** Whether its time was over before all of them went. */
  more: boolean;
  /** What an erase doesn't reach, a sentence each. */
  stays: string[];
}
