/**
 * Whether an answer about a seat's browser is one this build can read: the
 * one check every reader of `executor_browser`'s answer shares, and of a watch
 * stream's view, which carries the same answer.
 *
 * A CLOSED VALUE IS READ AS ITS LIST, never trusted to its type: through a
 * rolling upgrade a newer node records and answers values this bundle was
 * built before, and a word looked up for one is `undefined`. An answer that
 * fails is refused whole, never mapped to a default, and its reader says it
 * cannot say more.
 */

import {
  BROWSER_CHROMIUM_BUILDS,
  BROWSER_CHROMIUM_SANDBOXES,
  BROWSER_ENSURE_VERDICTS,
  BROWSER_RUN_STATES,
  BROWSER_STATUS_VERSION,
  BROWSER_SUPERVISOR_PRESENCES,
  BROWSER_VIEW_OUTCOMES,
  BROWSER_WITHHELD_CAUSES,
  BROWSER_WITHHELD_REASONS,
} from "../contract/browser.ts";
import type { BrowserUnwatchable, ExecutorBrowserAnswer, ExecutorBrowserRecord } from "./types.ts";

/** Whether value is one of list's. */
function listed(list: readonly string[], value: unknown): boolean {
  return typeof value === "string" && list.includes(value);
}

/** Whether value is one of list's, or "", which the engine sends for none. */
function listedOrNone(list: readonly string[], value: unknown): boolean {
  return value === "" || listed(list, value);
}

/** Whether b, a launch's browser as its record has it, holds only listed values. */
function readableBrowser(b: ExecutorBrowserRecord): boolean {
  return (
    listed(BROWSER_ENSURE_VERDICTS, b.state) &&
    listedOrNone(BROWSER_WITHHELD_REASONS, b.reason) &&
    listedOrNone(BROWSER_WITHHELD_CAUSES, b.cause) &&
    listedOrNone(BROWSER_CHROMIUM_BUILDS, b.build) &&
    listedOrNone(BROWSER_CHROMIUM_SANDBOXES, b.sandbox)
  );
}

/**
 * Whether answer can be read: its `v` a version up to this build's, and its
 * outcome, run state, check-in's supervisor and browser's verdict, reason,
 * cause, build and sandbox each on its list ("" where the engine sends none).
 * A check-in or browser is an object or null, never missing.
 */
export function readableAnswer(answer: ExecutorBrowserAnswer): boolean {
  const { v, checkin, browser } = answer;
  return (
    Number.isInteger(v) &&
    v >= 1 &&
    v <= BROWSER_STATUS_VERSION &&
    listed(BROWSER_VIEW_OUTCOMES, answer.outcome) &&
    listedOrNone(BROWSER_RUN_STATES, answer.running) &&
    (checkin === null ||
      (typeof checkin === "object" && listed(BROWSER_SUPERVISOR_PRESENCES, checkin.supervisor))) &&
    (browser === null || (typeof browser === "object" && readableBrowser(browser)))
  );
}

/**
 * Whether verdict, a job's browser as the executors row words it or its
 * launch's announcement records it (`browser.state`), is one this build knows.
 */
export function readableVerdict(
  verdict: string,
): verdict is (typeof BROWSER_ENSURE_VERDICTS)[number] {
  return listed(BROWSER_ENSURE_VERDICTS, verdict);
}

/** The outcomes a `409 no_browser` names: no browser, one withheld, or one below the floor. */
const UNWATCHABLE_OUTCOMES: readonly (typeof BROWSER_VIEW_OUTCOMES)[number][] = [
  "no_browser",
  "withheld",
  "live_view_unavailable",
];

/**
 * Whether envelope, a `409`'s body before a watch's stream or an end's
 * refusal, names an outcome a reader can word: `not_running` with its
 * record's status, or `no_browser` with an outcome, reason and cause each on
 * its list ("" for none) and a whole floor and Chromium major, as the engine
 * writes them.
 */
export function readableUnwatchable(
  envelope: Record<string, unknown>,
): envelope is Record<string, unknown> & BrowserUnwatchable {
  if (envelope.error === "not_running") return typeof envelope.status === "string";
  return (
    envelope.error === "no_browser" &&
    listed(UNWATCHABLE_OUTCOMES, envelope.outcome) &&
    listedOrNone(BROWSER_WITHHELD_REASONS, envelope.reason) &&
    listedOrNone(BROWSER_WITHHELD_CAUSES, envelope.cause) &&
    Number.isInteger(envelope.floor) &&
    Number.isInteger(envelope.chromium_major)
  );
}
