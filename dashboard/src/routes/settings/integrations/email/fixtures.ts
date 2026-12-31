/**
 * How agents' email can stand, written by hand for the suites and for looking at the page:
 * the answers of `email_status` that a company sees from its first day to a budget used up.
 */

import type {
  EmailBudget,
  EmailEntry,
  EmailNode,
  EmailRoom,
  EmailStatusAnswer,
  EmailStop,
  EmailTest,
  EmailTestName,
} from "~/contract/email.ts";
import type { CompanyDocument } from "~/protocol/types.ts";

export const DOMAIN = "agents.example.com";
export const SERVER = "mx.agents.example.com";
const ADDRESS = "203.0.113.25";
const ASKED = "2026-12-28T09:30:00Z";

/** The settings with all that email needs. */
export const EMAIL_SETTINGS = {
  domain: DOMAIN,
  server_name: SERVER,
  contact: "https://example.com/contact",
  postmaster: "maya",
  footer: "Example Ltd., 1 Main Street, Springfield",
  checks: { model: "big", second_model: "fleet:other" },
};

/** The company's document with `email` in it, or with none. */
export const companyWith = (email?: Record<string, unknown>): CompanyDocument => ({
  name: "Example",
  ...(email ? { email } : {}),
});

/** What each test says where it says yes. */
const SAID: Record<EmailTestName, string> = {
  builds: "Every live node runs a Crewlet that can take on the work an email starts.",
  settings: "No other server runs newer settings that this one couldn't take on.",
  check_model: "The first checking model has answered, and can be asked.",
  check_second_model: "The second checking model has answered, and can be asked.",
  dns_answers: "This machine's DNS servers answer.",
  address: `${SERVER} points to this server.`,
  dns: "Every entry stands that your agents' email comes in by and is proven with.",
  reverse_name: `${ADDRESS} leads back to ${SERVER}.`,
  out_25: "Gmail's mail server says hello to this one at port 25.",
  boxes_25: "No agent's container on this server reaches port 25.",
  other_boxes_25: "Every other server says the same of its own.",
  port: "Crewlet can listen at port 25.",
  lock: "An email of Crewlet's own was taken, proven and read here.",
  memory: "This server has the memory that email may take.",
  room: "This server's disk has room for an email.",
};

/** A test that says yes, or what `with_` says instead. */
export const test = (name: EmailTestName, with_: Partial<EmailTest> = {}): EmailTest => ({
  name,
  answer: "yes",
  said: SAID[name],
  asked: ASKED,
  ...with_,
});

/** Every test of a server, those in `but` with another answer. */
export const tests = (but: Partial<Record<EmailTestName, Partial<EmailTest>>> = {}): EmailTest[] =>
  (Object.keys(SAID) as EmailTestName[]).map((name) => test(name, but[name]));

/** A mail server that takes email, and sends it. */
export const server = (node: string, with_: Partial<EmailNode> = {}): EmailNode => ({
  node,
  server: true,
  said: true,
  carries: 1,
  state: "open",
  since: "2026-12-20T08:00:00Z",
  takes: true,
  works: true,
  sends: true,
  address: ADDRESS,
  tests: tests(),
  ...with_,
});

/** A node of the fleet that is no mail server. */
export const worker = (node: string, with_: Partial<EmailNode> = {}): EmailNode => ({
  node,
  server: false,
  said: true,
  carries: 1,
  state: "off",
  takes: false,
  works: false,
  sends: false,
  tests: [test("boxes_25")],
  ...with_,
});

const KEY = `v=DKIM1; k=rsa; p=${"MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A".repeat(12)}`;

/** Every entry of the DNS, each there. */
export const ENTRIES: EmailEntry[] = [
  {
    test: "mx",
    type: "MX",
    name: DOMAIN,
    value: `10 ${SERVER}.`,
    answer: "yes",
    said: "It is there.",
  },
  {
    test: "a",
    type: "A",
    name: SERVER,
    value: ADDRESS,
    answer: "yes",
    said: "It leads to this server.",
  },
  {
    test: "spf",
    type: "TXT",
    name: DOMAIN,
    value: `v=spf1 ip4:${ADDRESS} -all`,
    answer: "yes",
    said: "It lists this server.",
  },
  {
    test: "dkim",
    type: "TXT",
    name: `crewlet-1a2b3c4d._domainkey.${DOMAIN}`,
    value: KEY,
    split: [KEY.slice(0, 255), KEY.slice(255)],
    answer: "yes",
    said: "It has the company's key.",
  },
  {
    test: "dmarc",
    type: "TXT",
    name: `_dmarc.${DOMAIN}`,
    value: "v=DMARC1; p=reject; aspf=s",
    answer: "yes",
    said: "It is there.",
  },
  {
    test: "caa",
    type: "CAA",
    name: DOMAIN,
    value: '0 issue ";"',
    answer: "no",
    said: "This is advice, and nothing waits for it. An agent reads postmaster@agents.example.com, where a certificate authority may send the code that proves whose the domain is.",
  },
  {
    test: "reverse_name",
    type: "PTR",
    name: ADDRESS,
    value: `${SERVER}.`,
    answer: "yes",
    said: `${ADDRESS} leads back to ${SERVER}.`,
  },
];

/** What the engine says of an entry that nobody has made. */
const LACKS: Record<string, string> = {
  mx: `${DOMAIN} has no MX entry, so nobody's email finds your agents. Enter: \`MX ${DOMAIN} 10 ${SERVER}.\``,
  a: `${SERVER} has no A entry, so nobody finds your mail server. Enter: \`A ${SERVER} ${ADDRESS}\``,
  spf: `${DOMAIN} has no SPF entry, so others can't tell your agents' email from a forgery. Enter: \`TXT ${DOMAIN} v=spf1 ip4:${ADDRESS} -all\``,
  dkim: `crewlet-1a2b3c4d._domainkey.${DOMAIN} has no entry, so nobody can check the signature of your agents' email. Enter the TXT entry for that name: \`crewlet email status\` prints its value, whole and in two pieces.`,
  dmarc: `${DOMAIN} has no DMARC entry, so other mail servers may let through what only claims to be from your agents. Enter: \`TXT _dmarc.${DOMAIN} v=DMARC1; p=reject; aspf=s\``,
  reverse_name: `${ADDRESS} has no reverse name, and large mail servers take no email from such an address. Set it to ${SERVER} where you rent the server: its console calls it reverse DNS, rDNS or PTR.`,
};

/** The entries, with those of the kinds in `kinds` not made yet. */
export const entriesWithout = (...kinds: string[]): EmailEntry[] =>
  ENTRIES.map((e) => (kinds.includes(e.test) ? { ...e, answer: "no", said: LACKS[e.test]! } : e));

/** What the engine says of a limit until `ends`: once `used` alone fills it, a day has email wait. */
const room = (
  used: number,
  held: number,
  limit: number,
  period: EmailBudget["period"],
  ends: string,
): EmailRoom => {
  const left = Math.max(0, limit - used - held);
  const spent = used >= limit;
  return {
    used,
    held,
    limit,
    left,
    state: left === 0 ? "refusing" : used + held >= 0.9 * limit ? "near" : "ok",
    may: left > 0 ? "yes" : spent && period !== "day" ? "no" : "later",
    ...(spent ? { until: ends } : {}),
  };
};

/**
 * One window of the company's budget for `counts`, with `used` of `limit`, `byOutsiders` by people
 * outside the company and `byNew` of those by new writers.
 */
export const budget = (
  counts: "received" | "sent",
  used: number,
  limit: number,
  with_: Partial<EmailBudget> & { held?: number; byNew?: number; byOutsiders?: number } = {},
): EmailBudget => {
  const { held = 0, byNew = 0, byOutsiders = byNew, ...rest } = with_;
  const period = rest.period ?? "day";
  const resets_at = rest.resets_at ?? "2026-12-29T00:00:00Z";
  return {
    counts,
    period,
    resets_at,
    ...room(used, held, limit, period, resets_at),
    shares: [
      {
        of: "outsiders",
        percent: 75,
        ...room(byOutsiders, 0, Math.ceil((limit * 3) / 4), period, resets_at),
      },
      { of: "new", percent: 50, ...room(byNew, 0, Math.ceil(limit / 2), period, resets_at) },
    ],
    setting: `email.budget.${counts}.${period}`,
    ...rest,
  };
};

/** Email that is on, with every test and entry in order. */
export const OPEN: EmailStatusAnswer = {
  enabled: true,
  on: true,
  leaves: true,
  off: [],
  stop: null,
  domain: DOMAIN,
  entries: ENTRIES,
  systems: [],
  way_in: {
    answer: "yes",
    last: "2026-12-28T09:12:00Z",
    said: "Other mail servers reach yours: SPF shows that one outside brought an email.",
  },
  budgets: [budget("received", 12, 200), budget("sent", 9, 1000, { held: 3 })],
  nodes: [server("node-a"), worker("node-b")],
};

const SWITCHED_OFF = { why: "switch", said: "Email is off in the company's settings." };

/** Nothing of email in the settings. */
export const UNSET: EmailStatusAnswer = {
  enabled: false,
  on: false,
  leaves: false,
  off: [SWITCHED_OFF],
  stop: null,
  entries: [],
  systems: [],
  way_in: null,
  budgets: [],
  nodes: [
    server("node-a", {
      state: "off",
      takes: false,
      works: false,
      sends: false,
      tests: [test("boxes_25")],
    }),
  ],
};

/** Set up and off, with nothing in the DNS yet. */
export const OFF: EmailStatusAnswer = {
  ...UNSET,
  domain: DOMAIN,
  entries: entriesWithout("mx", "a", "spf", "dkim", "dmarc", "reverse_name"),
};

/** On, and waiting for the DNS and for the port outwards. */
export const WAITING: EmailStatusAnswer = {
  ...OPEN,
  leaves: false,
  entries: entriesWithout("dkim"),
  way_in: {
    answer: "cant_tell",
    said: "No email here shows that other mail servers reach yours, and no test of Crewlet's can see whether port 25 is open inwards.",
    do: "Once a server's door is open, write to an agent from a mailbox elsewhere, such as your own, and look here again.",
  },
  budgets: [budget("received", 0, 200), budget("sent", 0, 1000)],
  nodes: [
    server("node-a", {
      sends: false,
      tests: tests({
        dns: { answer: "no", said: LACKS.dkim! },
        out_25: {
          answer: "cant_tell",
          said: "Neither Gmail's nor Outlook.com's mail server answered. It is asked again.",
        },
      }),
    }),
  ],
};

export const STOP: EmailStop = {
  by: "Ana Ito",
  by_kind: "person",
  reason: "An answer promised a refund that nobody gave.",
  at: "2026-12-28T08:00:00Z",
  version: 7,
};

/** Stopped while it was on. */
export const STOPPED: EmailStatusAnswer = {
  ...OPEN,
  on: false,
  leaves: false,
  off: [{ why: "stopped", said: "Ana Ito stopped email." }],
  stop: STOP,
  nodes: [
    server("node-a", {
      state: "off",
      takes: false,
      works: false,
      sends: false,
      tests: [test("boxes_25")],
    }),
    worker("node-b"),
  ],
};

/** On, with everything used up that the company, and one agent, may send today. */
export const SPENT: EmailStatusAnswer = {
  ...OPEN,
  budgets: [
    budget("received", 184, 200),
    budget("sent", 1000, 1000),
    budget("sent", 100, 100, { agent: "maya", setting: "email.seat_budget.sent.day" }),
  ],
};

/** The body of a dry run that refuses a change, one problem each, by the keys of its setting. */
export const refusal = (...problems: [at: string[], kind: string, words: string][]) => ({
  error: "validation_error",
  detail: "the settings are refused",
  problems: problems.map(([segments, kind, words]) => ({
    path: segments.join("."),
    segments,
    kind,
    message: words,
  })),
});
