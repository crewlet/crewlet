/**
 * Who used a seat's browser during its turn: each `agent_turn_browser_held` of
 * the turn (`types.AgentTurnBrowserHeld`), read and worded. The node holding
 * the seat publishes one for each hold of a person's once it ended, with the
 * box's report of it where one came.
 *
 * A RECORD IS READ WHOLE OR LEFT OUT WHOLE, AND COUNTED. A field this reader
 * reads, of another shape than the engine's, means a record this build cannot
 * read: a hold drawn from the rest of it would say less than was recorded, or
 * more, and one left out unsaid would read as nobody having held the browser.
 * A WORD off one of the engine's lists is a later build's, and leaves the
 * record readable: such an end is said as one this version cannot name, and
 * such a result as no more than the hand-back. How fast the person's input
 * showed is the one part read apart: a shape this build does not know is an
 * input not measured.
 *
 * NOTHING IS SAID THE RECORD DOES NOT SAY. `armed_at` is when the node tracing
 * the hold first heard its box say it held the agent off, which after a seat
 * move or a restart is the next node's first hearing, and `agent_held_off`
 * whether the box's check-ins said the agent was connected to its browser
 * throughout, so each is said as heard from the box. Its report is said to be
 * its report, and the sites and tabs in it are those it saw load, open and
 * close while the person had the browser, never said to be the person's
 * doing. And `armed_at` is by that node's clock while the hold's two instants
 * are the store's, so nothing is reckoned between them.
 */

import { BROWSER_CONTROL_ENDS, BROWSER_HAND_BACK_RESULTS } from "~/contract/browser.ts";
import { fmtDuration, fmtExact, listed, plural, tsKey } from "~/lib/format.ts";
import type { EventRecord } from "~/protocol/index.ts";

/** How a hold ended (`coord.BrowserControlEnd`). */
type HoldEnd = (typeof BROWSER_CONTROL_ENDS)[number];

/** What a person said they did as they handed the browser back (`browser.HandBackResult`). */
type HandBackResult = (typeof BROWSER_HAND_BACK_RESULTS)[number];

/** A tab the box says opened or closed: its title and its origin, a page's words. */
export interface HeldTab {
  title: string;
  origin: string;
}

/** One measure of how fast a person's input showed, in ms, over its samples. */
export interface HoldTiming {
  samples: number;
  p50: number;
  p95: number;
}

/** What the box reported of a hold, its claim. */
export interface HoldReport {
  /** How many of the agent's calls it refused, and whether it stopped one already running. */
  refused: number;
  cut: boolean;
  /** The origins its tabs loaded. */
  origins: readonly string[];
  opened: readonly HeldTab[];
  closed: readonly HeldTab[];
  /** How many tabs opened or closed that the two lists leave out. */
  more: number;
}

/** A person's hold of the seat's browser, as its record says. */
export interface BrowserHold {
  /** The record's own id, the same however often the hold was published. */
  id: string;
  launchId: string;
  /** With the launch, which hold it is. */
  epoch: number;
  /** Who held it, by their seat's handle. */
  person: string;
  from: string;
  to: string;
  endedBy: HoldEnd | "unknown";
  /** "" where the record names none, or one this build does not know. */
  result: HandBackResult | "";
  /** The note they handed the browser back with, "" for none. */
  note: string;
  /** When the node tracing the hold first heard its box say it held the agent off, "" for never. */
  armedAt: string;
  /** Whether the box's check-ins said the agent was connected to its browser throughout. */
  connected: boolean;
  /** Null where no report came. */
  report: HoldReport | null;
  /** By the person's screen, and by the box; null where not measured. */
  onScreen: HoldTiming | null;
  inBox: HoldTiming | null;
}

/** The holds a turn's records carry: each this build can read, and how many it cannot. */
export interface TurnHolds {
  read: readonly BrowserHold[];
  unread: number;
}

const isText = (v: unknown): v is string => typeof v === "string";
const isName = (v: unknown): v is string => isText(v) && v.trim() !== "";
const isInstant = (v: unknown): v is string => isText(v) && tsKey(v) > 0;
const isCount = (v: unknown): v is number => typeof v === "number" && Number.isInteger(v) && v >= 0;
const isTabs = (v: unknown): v is HeldTab[] =>
  Array.isArray(v) && v.every((t) => isText(t?.title) && isText(t?.origin));

/** word where it is on the engine's list, else fallback. */
function known<T extends string, F>(list: readonly T[], word: string, fallback: F): T | F {
  return (list as readonly string[]).includes(word) ? (word as T) : fallback;
}

/** Every hold the turn's records carry that this build can read, in their order, and how many it cannot. */
export function browserHolds(events: readonly EventRecord[]): TurnHolds {
  const records = events.filter((e) => e.type === "agent_turn_browser_held");
  const read = records.flatMap((e) => holdOf(e) ?? []);
  return { read, unread: records.length - read.length };
}

/** The hold a record carries, or null for one this build cannot read. */
function holdOf(e: EventRecord): BrowserHold | null {
  const p = (e.payload ?? {}) as Record<string, unknown>;
  const { launch_id, epoch, person, from, to, ended_by, armed_at } = p;
  const { agent_held_off, box_report, result = "", note = "" } = p;
  const report = box_report === true ? reportOf(p) : null;
  if (
    !isName(launch_id) ||
    !isCount(epoch) ||
    epoch < 1 ||
    !isName(person) ||
    !isInstant(from) ||
    !isInstant(to) ||
    !isName(ended_by) ||
    !isText(result) ||
    !isText(note) ||
    !(armed_at === undefined || isInstant(armed_at)) ||
    typeof agent_held_off !== "boolean" ||
    !(box_report === false || report)
  )
    return null;
  const latency = p.latency as Record<string, unknown> | null | undefined;
  return {
    id: e.id,
    launchId: launch_id,
    epoch,
    person,
    from,
    to,
    endedBy: known(BROWSER_CONTROL_ENDS, ended_by, "unknown"),
    result: known(BROWSER_HAND_BACK_RESULTS, result, ""),
    note: note.trim() ? note : "",
    armedAt: armed_at ?? "",
    connected: agent_held_off,
    report,
    onScreen: timingOf(latency?.key_to_paint),
    inBox: timingOf(latency?.box),
  };
}

/** The box's report a record carries, or null for one this build cannot read. */
function reportOf(p: Record<string, unknown>): HoldReport | null {
  const { model_refused: refused, cut, origins, tabs_more: more } = p;
  const { tabs_opened: opened, tabs_closed: closed } = p;
  if (!isCount(refused) || typeof cut !== "boolean" || !isCount(more)) return null;
  if (!Array.isArray(origins) || !origins.every(isText)) return null;
  if (!isTabs(opened) || !isTabs(closed)) return null;
  return { refused, cut, origins, opened, closed, more };
}

/** One measure of a hold's latency, or null for none, or a shape this build does not know. */
function timingOf(raw: unknown): HoldTiming | null {
  const { samples, p50_ms: p50, p95_ms: p95 } = (raw ?? {}) as Record<string, unknown>;
  return isCount(samples) && samples > 0 && isCount(p50) && isCount(p95)
    ? { samples, p50, p95 }
    : null;
}

/** Words with instants in them, each drawn as a time in the reader's zone. */
export type Said = readonly (string | { at: string })[];

/**
 * Each end but a hand-back, in the words the person is told theirs in
 * (`../browser/control/words.ts`), said of somebody else: `lapsed` names no
 * cause, nor the lease a reader of another's hold never renewed, and
 * `job_ended` names a park, which ends a hold as the job's end does.
 */
const END_WORDS: Record<Exclude<HoldEnd, "handed_back"> | "unknown", string> = {
  released: "They let go of the browser.",
  lapsed: "Control ended: it timed out.",
  idle: "Control ended: they stopped using the browser.",
  job_ended: "Control ended: the agent's job ended, or paused to wait for an answer.",
  revoked: "Control ended: they were no longer allowed to control this browser.",
  unknown: "This version of the dashboard cannot say how it ended.",
};

/** What a person says they did as they hand the browser back, as the engine words it. */
const SAID: Record<HandBackResult, string> = {
  done: "did what they took it for",
  couldnt: "could not do what they took it for",
};

/** How a hold ended, in a sentence, a hand-back with what the person said they did. */
export function endWords(h: BrowserHold): string {
  if (h.endedBy !== "handed_back") return END_WORDS[h.endedBy];
  const said = h.result ? `, saying they ${SAID[h.result]}` : "";
  return `They handed the browser back${h.note ? " with a note" : ""}${said}.`;
}

/**
 * Whether the agent was held off its browser, as its box told Crewlet: when
 * the node tracing the hold first heard so, which a node the seat moved from
 * may have heard earlier, so never "from". With no word that it was, what the
 * box did say is: that it refused the agent's new calls, which it does from
 * the moment it is given the hold, before it has the agent held off; and that
 * the agent stayed connected to the browser.
 */
export function agentSaid(h: BrowserHold): Said {
  if (h.armedAt) {
    return [
      "Held off the browser, as its box told Crewlet at ",
      { at: h.armedAt },
      h.connected ? "" : ", but not that it stayed connected to it",
    ];
  }
  const heard = [
    ...(h.report && h.report.refused > 0 ? ["that its new calls were refused"] : []),
    ...(h.connected ? ["that it stayed connected to it"] : []),
  ];
  const only = heard.length > 0 ? `, only ${listed(heard)}` : "";
  return [`Its box did not tell Crewlet that it was held off the browser${only}`];
}

/**
 * What the box's report counts of the agent's browser calls, or "" for none
 * refused or stopped: "none refused" reads as calls that went through.
 */
export function callsWords({ refused, cut }: HoldReport): string {
  if (!refused) return cut ? "One already running was stopped" : "";
  return `${fmtExact(refused)} refused${cut ? ", and one already running was stopped" : ""}`;
}

/** One measure of how fast the person's input showed. */
export function timingWords(t: HoldTiming): string {
  return `half within ${fmtDuration(t.p50)}, 95% within ${fmtDuration(t.p95)} (${plural(t.samples, "sample")})`;
}

/**
 * How long a hold was held, or "" where its end reads at or before its take:
 * THE STORE'S TWO INSTANTS are each its leader's at the write, so a leader
 * moved between them can put them in either order, and the record then says
 * no length at all.
 */
export function heldLength(h: BrowserHold): string {
  const length = tsKey(h.to) - tsKey(h.from);
  return length > 0 ? fmtDuration(length) : "";
}

/** That this build cannot read `unread` of the turn's holds, beside the `read` it can. */
export function unreadWords(unread: number, read: number): string {
  const records = plural(unread, read ? "more record" : "record");
  return `This version of the dashboard cannot read ${records} of a person using the agent's browser: reload the page.`;
}
