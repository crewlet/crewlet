/**
 * How agents' email stands, as its page and its line in the list say it: one state, what it
 * waits for, and each test once for all the servers that found the same.
 *
 * NOTHING HERE JUDGES A SERVER. Every yes and no is the engine's (`email_status`), in its
 * words. What is worked out is which sentence stands on top, and what is read first.
 */

import {
  EMAIL_ADDRESS_TEST,
  EMAIL_ADVICE_ENTRY,
  EMAIL_OFF_STOPPED,
  EMAIL_OFF_SWITCH,
  EMAIL_REVERSE_ENTRY,
  EMAIL_SENDING_TESTS,
  type EmailAnswer,
  type EmailBudget,
  type EmailEntry,
  type EmailNode,
  type EmailStatusAnswer,
  type EmailStop,
  type EmailTestName,
} from "~/contract/email.ts";
import { PERIOD_WORDS } from "~/lib/budget.ts";
import { humanize, plural } from "~/lib/format.ts";
import { loginWords } from "~/lib/login.ts";

/** What each test is about, over the sentence that its server gives. */
const TEST_TITLES: Record<EmailTestName, string> = {
  builds: "The Crewlet on each server",
  settings: "The settings on each server",
  check_model: "The model that reads every email",
  check_second_model: "The second model",
  address: "The mail server’s name",
  dns: "The DNS entries",
  reverse_name: "The reverse name",
  out_25: "The way out",
  boxes_25: "The agents’ boxes",
  other_boxes_25: "The agents’ boxes on the other servers",
  port: "The port that emails come in at",
  lock: "The lock around each email",
  memory: "The server’s memory",
  room: "The room for emails",
};

const TEST_ORDER = Object.keys(TEST_TITLES);

/** A test's name in words: its own name read as words for one that a later engine asks. */
export function testTitle(name: string): string {
  return Object.hasOwn(TEST_TITLES, name) ? TEST_TITLES[name as EmailTestName] : humanize(name);
}

/** One thing that email needs, and what there is to say of it. */
export interface Thing {
  key: string;
  title: string;
  answer: EmailAnswer;
  said: string;
  /** The servers that found it, none where it is about no server. */
  servers: string[];
  /** When it was looked at: of several servers, the longest ago. */
  asked?: string;
}

/** How email stands: `unset` while the settings name no domain. */
export type EmailState = "unset" | "off" | "waiting" | "on" | "stopped";

export interface Standing {
  state: EmailState;
  /** What stands in the way, what says no before what nobody can tell. */
  open: Thing[];
  /** Every other test: the ones that say yes, and a server's own whose name leads to another. */
  rest: Thing[];
  /** Whether a server takes email now. */
  receives: boolean;
  /** Whether what agents write waits: every mail server lacks something of its way out. */
  sendingHeld: boolean;
  /** Whether a server is asked for hardly anything before its name leads to it. */
  othersFollow: boolean;
}

export function standingOf(status: EmailStatusAnswer): Standing {
  // A SERVER WHOSE NAME LEADS TO ANOTHER ONE takes no email, and lacks nothing.
  const led = status.nodes.some((n) => answerOf(n, EMAIL_ADDRESS_TEST) === "yes");
  const { open, rest } = testsOf(status.nodes, led);
  const reasons = reasonsOf(status);
  const missing = status.enabled ? open : [...entriesMissing(status.entries), ...open];
  const all = [...reasons, ...serversMissing(status.nodes), ...missing];
  const receives = status.on && status.nodes.some((n) => n.takes);
  const servers = status.nodes.filter((n) => n.server);
  return {
    state: stateOf(status, all.length > 0 || !receives),
    open: [...all.filter((t) => t.answer === "no"), ...all.filter((t) => t.answer !== "no")],
    rest,
    receives,
    sendingHeld:
      servers.length > 0 &&
      servers.every((n) => EMAIL_SENDING_TESTS.some((name) => answerOf(n, name) === "no")),
    othersFollow: !led && status.nodes.some((n) => answerOf(n, EMAIL_ADDRESS_TEST) === "no"),
  };
}

function stateOf(status: EmailStatusAnswer, waits: boolean): EmailState {
  if (status.stop) return "stopped";
  if (!status.enabled) return status.domain ? "off" : "unset";
  return waits ? "waiting" : "on";
}

function answerOf(node: EmailNode, test: string): EmailAnswer | undefined {
  return node.tests.find((t) => t.name === test)?.answer;
}

/**
 * Why there is no email, but for the switch and the stop, which the page has a control for. A
 * server that hasn't heard yet that the stop is lifted says so for a moment longer.
 */
function reasonsOf(status: EmailStatusAnswer): Thing[] {
  return status.off
    .filter((o) => o.why !== EMAIL_OFF_SWITCH && o.why !== EMAIL_OFF_STOPPED)
    .map((o, i) => ({
      key: `off:${o.why}:${i}`,
      title: o.said,
      answer: "no",
      said: o.do ?? "",
      servers: [],
    }));
}

/** No server that can take email, or one that has said nothing of it. */
function serversMissing(nodes: readonly EmailNode[]): Thing[] {
  if (!nodes.some((n) => n.server))
    return [
      {
        key: "role",
        title: "A mail server",
        answer: "no",
        said:
          "No node of yours has the role `mail`. Add it beside `data` to the `node.roles` of one " +
          "that is to take email, and restart it.",
        servers: [],
      },
    ];
  const silent = nodes.filter((n) => n.server && !n.said).map((n) => n.node);
  if (silent.length === 0) return [];
  return [
    {
      key: "silent",
      title: "A server that says nothing of email",
      answer: "cant_tell",
      said: "It has only just started, or its Crewlet knows nothing of email.",
      servers: silent,
    },
  ];
}

/** What the DNS lacks, while no server is asked for it: with email off. */
function entriesMissing(entries: readonly EmailEntry[]): Thing[] {
  const needed = entries.filter((e) => e.test !== EMAIL_ADVICE_ENTRY);
  const lacking = needed.filter((e) => e.answer === "no").length;
  const unsure = needed.filter((e) => e.answer === "cant_tell").length;
  if (lacking + unsure === 0) return [];
  const of = (n: number) => `${n} of ${needed.length}`;
  return [
    {
      key: "entries",
      title: TEST_TITLES.dns,
      answer: lacking > 0 ? "no" : "cant_tell",
      said:
        lacking > 0
          ? `${of(lacking)} aren’t there yet. They stand below, to be copied.`
          : `Nobody can say yet whether ${of(unsure)} are right.`,
      servers: [],
    },
  ];
}

/** Every test, once for all the servers that found the same. */
function testsOf(nodes: readonly EmailNode[], led: boolean): Pick<Standing, "open" | "rest"> {
  const open = new Map<string, Thing>();
  const rest = new Map<string, Thing>();
  for (const node of nodes)
    for (const t of node.tests) {
      const into = t.answer === "yes" || (led && t.name === EMAIL_ADDRESS_TEST) ? rest : open;
      const key = JSON.stringify([t.name, t.answer, t.said]);
      const same = into.get(key);
      if (!same) {
        into.set(key, {
          key,
          title: testTitle(t.name),
          answer: t.answer,
          said: t.said ?? "",
          servers: [node.node],
          ...(t.asked ? { asked: t.asked } : {}),
        });
        continue;
      }
      same.servers.push(node.node);
      if (t.asked && (!same.asked || Date.parse(t.asked) < Date.parse(same.asked)))
        same.asked = t.asked;
    }
  return { open: inOrder(open), rest: inOrder(rest) };
}

/** In the engine's order of the tests, whichever server was read first. */
function inOrder(things: ReadonlyMap<string, Thing>): Thing[] {
  const place = ([key]: [string, Thing]) => {
    const at = TEST_ORDER.indexOf((JSON.parse(key) as [string])[0]);
    return at < 0 ? TEST_ORDER.length : at;
  };
  return [...things].sort((a, b) => place(a) - place(b)).map(([, thing]) => thing);
}

/** A state's word and tone, in the list and in the page's header. */
export const STATE_WORDS = {
  unset: { label: "Not set up", tone: "neutral" },
  off: { label: "Off", tone: "neutral" },
  waiting: { label: "Waiting", tone: "warning" },
  on: { label: "On", tone: "success" },
  stopped: { label: "Stopped", tone: "danger" },
} as const satisfies Record<EmailState, { label: string; tone: string }>;

/** The one sentence that says how email stands, on its page and wherever it needs a look. */
export function sentenceOf({ state, open }: Pick<Standing, "state" | "open">): string {
  switch (state) {
    case "unset":
      return "Give every agent an email address of its own";
    case "off":
      return "Email is set up, and off";
    case "on":
      return "Email is on";
    case "stopped":
      return "Email is stopped: nothing comes in and nothing leaves";
    case "waiting":
      return open.length > 0
        ? `Email is on, and waits for ${plural(open.length, "thing")}`
        : "Email is on, and no server takes any yet";
  }
}

/** Who stopped email. A stop that a later Crewlet wrote in another shape comes without. */
export function stoppedBy(stop: EmailStop): string {
  if (stop.by_kind === "system") return "Crewlet itself";
  return stop.by ? loginWords(stop.by) : "Somebody";
}

/** The entries by where each is made: in the DNS of the domain, or where the server is rented. */
export function entriesByPlace(entries: readonly EmailEntry[]): {
  domain: EmailEntry[];
  host: EmailEntry[];
} {
  return {
    domain: entries.filter((e) => e.test !== EMAIL_REVERSE_ENTRY),
    host: entries.filter((e) => e.test === EMAIL_REVERSE_ENTRY),
  };
}

/** Where to find the value of an entry that no server knows. */
export function unknownValue(entry: EmailEntry): string {
  return entry.type === "A"
    ? "This server’s public IPv4 address: its host shows it."
    : "What your relay’s own pages say to enter for SPF.";
}

/**
 * An entry's value as a form takes it, "" where nobody knows it. A reverse name's form wants
 * it without the dot at its end.
 */
export function entryValue(entry: EmailEntry): string {
  const value = entry.value ?? "";
  return entry.test === EMAIL_REVERSE_ENTRY ? value.replace(/\.$/, "") : value;
}

/** The entries as text, a line for each, for whoever looks after the DNS. */
export function entriesText(entries: readonly EmailEntry[]): string {
  return entries
    .map((e) => `${e.type} ${e.name} ${entryValue(e) || `(${unknownValue(e)})`}`)
    .join("\n");
}

const PERIODS = ["day", "week", "month"] as const;

/** The company's own windows of what it receives and what it sends, the shortest first. */
export function companyBudgets(budgets: readonly EmailBudget[]): EmailBudget[] {
  return (["received", "sent"] as const).flatMap((counts) =>
    PERIODS.flatMap((period) =>
      budgets.filter((b) => !b.agent && b.counts === counts && b.period === period),
    ),
  );
}

/** "12 emails came and 9 went today", each way in the shortest window that the company has. */
export function cameAndWent(budgets: readonly EmailBudget[]): string {
  const windows = companyBudgets(budgets);
  const [came, went] = (["received", "sent"] as const).map((counts) => {
    const b = windows.find((w) => w.counts === counts);
    return b && { n: b.used, when: PERIOD_WORDS[b.period] };
  });
  if (!came || !went) return "";
  const both = came.when === went.when;
  const first = `${plural(came.n, "email")} came${both ? "" : ` ${came.when}`}`;
  return `${first} and ${went.n.toLocaleString()} went ${went.when}.`;
}

/** The agents' windows that are used up, or nearly. */
export function agentsShort(budgets: readonly EmailBudget[]): EmailBudget[] {
  return budgets.filter((b) => b.agent && (b.state !== "ok" || b.new.state !== "ok"));
}
