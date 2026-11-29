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
import type { ExecutorBrowserAnswer, ExecutorBrowserRecord } from "./types.ts";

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

/** Whether verdict, the executors row's word for a job's browser, is one this build knows. */
export function readableVerdict(verdict: string): boolean {
  return listed(BROWSER_ENSURE_VERDICTS, verdict);
}
