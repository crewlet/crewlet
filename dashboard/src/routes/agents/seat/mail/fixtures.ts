/**
 * Maya's email, written by hand for the suites and for looking at the tab: the answers of
 * `email_messages`, `email_message` and `POST /email/erase` in the shape and the words of the
 * engine's (`internal/api/queries`, `internal/api/emailapi`).
 */

import type {
  EmailEraseAnswer,
  EmailEraseCheck,
  EmailMessageAnswer,
  EmailParty,
  EmailRow,
  EmailsAnswer,
} from "~/contract/email.ts";

export const MAYA = "maya@agents.example.com";

/** The moment these answers are of: a Monday at noon. */
export const NOON = Date.parse("2026-12-28T12:00:00Z");

/** An id of an email or a conversation, by its last digits. */
export const id = (n: number): string => `019b5f7e-6c00-7abc-8def-${String(n).padStart(12, "0")}`;

const TOM: EmailParty = {
  who: "outsider",
  address: "tom@customer.example",
  name: "Tom Meyer",
  proof: "SPF and DKIM",
};
const JANE: EmailParty = {
  who: "person",
  address: "jane.doe@example.com",
  name: "Jane Doe",
  seat: "jane",
  proof: "SPF and DKIM",
};

/** One email that Tom wrote and that Maya was given, with `over` laid on top. */
export const email = (over: Partial<EmailRow> = {}): EmailRow => ({
  id: id(1),
  thread: id(1),
  agent: "maya",
  out: false,
  kind: "mail",
  state: "handed",
  party: TOM,
  subject: "Invoice 2231",
  at: "2026-12-28T10:00:00Z",
  late: false,
  tries: 0,
  rewrites: 0,
  size: 4096,
  ...over,
});

/** One that Maya wrote, with `over` laid on top. */
export const sent = (over: Partial<EmailRow> = {}): EmailRow =>
  email({ out: true, kind: "answer", state: "delivered", tries: 1, ...over });

/**
 * A line that is no letter: the engine keeps its kind, its time and its conversation, whom it takes
 * its writer for, and nothing else.
 */
const note = (kind: "automatic" | "returned", said: string, over: Partial<EmailRow>): EmailRow =>
  email({ kind, state: "closed", said, party: { who: "outsider" }, subject: "", size: 0, ...over });

/** Somebody's program answered that he is away. */
export const awayReply = (over: Partial<EmailRow> = {}): EmailRow =>
  note("automatic", "An automatic reply. Of its words nothing is kept.", over);

/** A mail server gave word that an email of Maya's didn't arrive. */
export const bounce = (over: Partial<EmailRow> = {}): EmailRow =>
  note(
    "returned",
    "Another mail server's notice that an email didn't arrive. Of its words nothing is kept.",
    over,
  );

/** What was refused belongs to no conversation, and nothing is kept of what it says. */
export const refused = (over: Partial<EmailRow> = {}): EmailRow => {
  const row = email({ state: "refused", size: 0, ...over });
  delete row.thread;
  return row;
};

/** Tom's question, Maya's answer, and what Tom wrote then, which waits. */
export const TALK: EmailRow[] = [
  email({
    id: id(3),
    answers: id(2),
    subject: "Re: Invoice 2231",
    at: "2026-12-28T11:20:00Z",
    answer_by: "2026-12-29T10:50:00Z",
  }),
  sent({
    id: id(2),
    answers: id(1),
    subject: "Re: Invoice 2231",
    at: "2026-12-28T10:12:00Z",
    encryption: "to_server",
  }),
  email({ state: "answered" }),
];

/** What the filters hold: one conversation for each way an email can end or wait. */
export const LIST: EmailRow[] = [
  ...TALK,
  sent({
    id: id(12),
    thread: id(11),
    answers: id(11),
    party: JANE,
    subject: "Re: Numbers for Friday",
    at: "2026-12-28T09:40:00Z",
    encryption: "none",
  }),
  email({
    id: id(11),
    thread: id(11),
    state: "answered",
    party: JANE,
    subject: "Numbers for Friday",
    at: "2026-12-28T09:30:00Z",
  }),
  refused({
    id: id(21),
    reason: "spam",
    said: "The checks took it for spam.",
    ref: "7K2F-9XQ1",
    party: { ...TOM, address: "offers@shop.example", name: "Best offers" },
    subject: "Only today: 90 % off",
    at: "2026-12-28T08:15:00Z",
  }),
  refused({
    id: id(22),
    reason: "unproven",
    said: "Neither SPF nor DKIM proves that it comes from the domain in its From line.",
    party: { who: "outsider", address: "ceo@example.org", name: "Jane Doe" },
    subject: "Urgent payment",
    at: "2026-12-27T17:02:00Z",
  }),
  sent({
    id: id(31),
    thread: id(31),
    kind: "first",
    state: "undelivered",
    reason: "550 5.1.1 no such user",
    said: "The other mail server said: 550 5.1.1 no such user",
    party: { who: "outsider", address: "ann@supplier.example" },
    subject: "An offer for 200 chairs",
    at: "2026-12-27T14:00:00Z",
  }),
  email({
    id: id(41),
    thread: id(41),
    state: "closed",
    reason: "system",
    said: "It came from a system or a site, which gets no answer.",
    party: {
      who: "system",
      address: "no-reply@billing.example.net",
      seat: "Bills",
      proof: "DKIM",
    },
    subject: "Your invoice for December",
    at: "2026-12-26T06:00:00Z",
  }),
];

/** A page of a list. */
export const page = (emails: EmailRow[], over: Partial<EmailsAnswer> = {}): EmailsAnswer => ({
  emails,
  more: false,
  ...over,
});

/** What Tom's first email says, as the checks and Maya read it. */
export const TOM_WROTE = `⟦subject⟧ Invoice 2231
⟦file 1, 86 KiB, a document, not read⟧ invoice-2231.pdf (application/pdf)

⟦text⟧
Hello Maya,

we have paid invoice 2231 twice. Could you send one of the two back?
The bank says it is this one: ⟦link 1: https://bank.example/t/2231⟧

Tom`;

/** What Maya answers: her own words, in which no remark stands. */
const MAYA_WROTE = `Hello Tom,

thank you. The bank shows both payments, so you get one of them back within five days, on the account it came from.`;

/** Who asked for an answer to somebody outside: nobody of the company. */
export const NOBODY_ASKED =
  "Nobody of the company asked for it. The agent answers an email that somebody wrote to it.";

/** One email with what it says, with `over` laid on top. */
export const whole = (
  row: EmailRow,
  over: Partial<EmailMessageAnswer> = {},
): EmailMessageAnswer => ({
  email: row,
  text: row.size === 0 ? "" : row.out ? MAYA_WROTE : TOM_WROTE,
  unseen: 0,
  ...(row.out ? { order: NOBODY_ASKED } : {}),
  original: row.size > 0,
  ...over,
});

export const CHECK: EmailEraseCheck = {
  emails: 3,
  more: false,
  unanswered: 0,
  agents: ["maya"],
  oldest: "2026-12-28T10:00:00Z",
  newest: "2026-12-28T11:20:00Z",
};

export const ERASED: EmailEraseAnswer = {
  erased: 3,
  more: false,
  stays: [
    "Backups made before now still have these emails, until each backup is deleted.",
    "What an agent took from them into its memory, a page, a task, a chat or a file is still there: delete it there.",
  ],
};
