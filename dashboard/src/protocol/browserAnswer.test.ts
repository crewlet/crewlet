/**
 * Which answers about a seat's browser a reader may word: the one check the
 * box card and a watch's stream share.
 */

import { expect, test } from "vitest";
import { readableAnswer, readableUnwatchable, readableVerdict } from "./browserAnswer.ts";
import type { ExecutorBrowserAnswer } from "./types.ts";

/** A withheld browser's answer, as the engine sends it, with what `extra`
 *  changes, values this build's types do not allow among them. */
function answer(extra: Record<string, unknown> = {}): ExecutorBrowserAnswer {
  return {
    v: 1,
    turn_id: "turn-1",
    launch_id: "job-1",
    outcome: "withheld",
    status: "",
    node: "",
    floor: 153,
    browser: {
      state: "withheld",
      reason: "playwright_missing",
      cause: "npm_too_old",
      chromium: "",
      chromium_major: 0,
      build: "",
      sandbox: "",
      outdated: false,
    },
    running: "",
    checkin: { connected: true, supervisor: "answering", since: "2026-06-15T12:00:00Z" },
    relay_seen: null,
    watchers: [],
    watchers_more: 0,
    control: null,
    may_control: false,
    ...extra,
  } as unknown as ExecutorBrowserAnswer;
}

/** The answer's browser with what `extra` changes. */
const browser = (extra: Record<string, unknown>) => ({ ...answer().browser, ...extra });

/** A person's hold of the browser, the reader's, with what `extra` changes. */
const held = (extra: Record<string, unknown> = {}) => ({
  phase: "held",
  epoch: 4,
  holder: "ana",
  you: true,
  since: "2026-06-15T12:00:00Z",
  ...extra,
});

// AN ANSWER IS READ ONLY WHILE EVERY CLOSED VALUE IN IT IS ON ITS LIST, "" only
// where the engine sends it for none, a check-in, a browser and a control each
// an object or null, a live tenure numbered with its holder, mark and instant,
// nobody's control exactly as the engine writes it, whether the reader may
// take the browser a flag, and its `v` a version up to this build's: anything
// else is a newer build's, and is refused whole rather than worded as the
// nearest known value.
//
// Mutation: let an outcome be "", drop the version's bound, let a tenure's
// epoch be 0, or read control's phase and epoch alone, and this names the case.
test("an answer is read only with each closed value on its list and a known version", () => {
  const cases: [string, Record<string, unknown>, boolean][] = [
    ["a withheld browser", {}, true],
    [
      "a ready one, all its claims made",
      {
        outcome: "ready",
        running: "restarting",
        browser: browser({
          state: "ready",
          reason: "",
          cause: "",
          build: "untested",
          sandbox: "waived",
        }),
      },
      true,
    ],
    [
      "nothing the holder or the record told",
      { outcome: "not_running", browser: null, checkin: null },
      true,
    ],
    ["an outcome off the list", { outcome: "streaming" }, false],
    ["no outcome", { outcome: "" }, false],
    ["a run state off the list", { running: "sleeping" }, false],
    [
      "a presence off the list",
      { checkin: { connected: true, supervisor: "away", since: "" } },
      false,
    ],
    ["a check-in missing", { checkin: undefined }, false],
    ["a verdict off the list", { browser: browser({ state: "partial" }) }, false],
    ["no verdict", { browser: browser({ state: "" }) }, false],
    ["a reason off the list", { browser: browser({ reason: "kernel_old" }) }, false],
    ["a cause off the list", { browser: browser({ cause: "kernel" }) }, false],
    ["a build off the list", { browser: browser({ build: "patched" }) }, false],
    ["a sandbox off the list", { browser: browser({ sandbox: "relaxed" }) }, false],
    ["a browser missing", { browser: undefined }, false],
    ["a newer version", { v: 2 }, false],
    ["no version", { v: 0 }, false],
    ["a version that is no number", { v: "1" }, false],
    ["the reader's own hold", { control: held(), may_control: true }, true],
    ["a take the box has yet to hold", { control: held({ phase: "taking", epoch: 1 }) }, true],
    [
      "nobody holding it",
      { control: held({ phase: "free", epoch: 0, holder: "", you: false, since: null }) },
      true,
    ],
    ["a phase off the list", { control: held({ phase: "arming" }) }, false],
    ["a tenure with no epoch", { control: held({ epoch: 0 }) }, false],
    ["a tenure with no holder member", { control: held({ holder: undefined }) }, false],
    ["a tenure whose mark is no flag", { control: held({ you: "true" }) }, false],
    ["a tenure with no instant", { control: held({ since: null }) }, false],
    [
      "nobody holding it, numbered",
      { control: held({ phase: "free", epoch: 3, holder: "", you: false, since: null }) },
      false,
    ],
    [
      "nobody holding it, with a holder",
      { control: held({ phase: "free", epoch: 0, holder: "ana", you: false, since: null }) },
      false,
    ],
    [
      "nobody holding it, the reader's",
      { control: held({ phase: "free", epoch: 0, holder: "", you: true, since: null }) },
      false,
    ],
    [
      "nobody holding it, since an instant",
      { control: held({ phase: "free", epoch: 0, holder: "", you: false }) },
      false,
    ],
    ["an epoch that is no whole number", { control: held({ epoch: 4.5 }) }, false],
    ["an epoch that is no number", { control: held({ epoch: "4" }) }, false],
    ["control that is no object", { control: "held" }, false],
    ["control missing", { control: undefined }, false],
    ["whether the reader may take it missing", { may_control: undefined }, false],
    ["whether the reader may take it no flag", { may_control: "true" }, false],
  ];
  for (const [what, extra, readable] of cases) {
    expect(readableAnswer(answer(extra)), what).toBe(readable);
  }
});

// AN OUTCOME IN A STREAM'S PLACE IS READ ONLY AS THE ENGINE WRITES IT: a `409
// not_running` with its record's status, or a `409 no_browser` with an outcome
// a watch is refused for, its reason and cause each on its list or "", and a
// whole floor and Chromium major; an end carries the same envelope. Anything
// else is a newer build's, and its reader says it cannot say more. Mutation:
// let any outcome stand for no browser, or a cause off its list, and this
// names the case.
test("an outcome in a stream's place is read only as the engine writes it", () => {
  const notRunning = {
    error: "not_running",
    message: "The run is not running.",
    status: "replaced",
  };
  const withheld = {
    error: "no_browser",
    message: "The job has no browser to show.",
    outcome: "withheld",
    reason: "playwright_missing",
    cause: "npm_too_old",
    floor: 153,
    chromium_major: 0,
  };
  const none = { reason: "", cause: "" };
  const cases: [string, Record<string, unknown>, boolean][] = [
    ["a launch a later one replaced", notRunning, true],
    ["a run with no record left", { ...notRunning, status: "" }, true],
    ["not running, no status", { error: "not_running" }, false],
    ["a withheld browser", withheld, true],
    ["a job with no browser", { ...withheld, ...none, outcome: "no_browser" }, true],
    [
      "a browser below the floor",
      { ...withheld, ...none, outcome: "live_view_unavailable", chromium_major: 150 },
      true,
    ],
    ["an outcome a watch is not refused for", { ...withheld, outcome: "ready" }, false],
    ["an outcome off the list", { ...withheld, outcome: "frozen" }, false],
    ["a reason off the list", { ...withheld, reason: "kernel_old" }, false],
    ["a cause off the list", { ...withheld, cause: "kernel" }, false],
    ["a floor that is no number", { ...withheld, floor: "153" }, false],
    ["no Chromium major", { ...withheld, chromium_major: undefined }, false],
    ["another refusal", { error: "unauthorized", reason: "not_lead", grants: ["admin"] }, false],
  ];
  for (const [what, envelope, readable] of cases) {
    expect(readableUnwatchable(envelope), what).toBe(readable);
  }
});

// THE EXECUTORS ROW'S WORD AND A LAUNCH ANNOUNCEMENT'S VERDICT ARE READ AS
// THEIR LIST TOO: a verdict a newer build records is not one this build has a
// word for, and the trace's span carries none for it.
test("a verdict, a row's or an announcement's, is read only when it is one this build knows", () => {
  expect(readableVerdict("ready")).toBe(true);
  expect(readableVerdict("withheld")).toBe(true);
  expect(readableVerdict("partial")).toBe(false);
  expect(readableVerdict("")).toBe(false);
});
