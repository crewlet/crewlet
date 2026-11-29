/**
 * Which answers about a seat's browser a reader may word: the one check the
 * box card and a watch's stream share.
 */

import { expect, test } from "vitest";
import { readableAnswer, readableVerdict } from "./browserAnswer.ts";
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
    ...extra,
  } as unknown as ExecutorBrowserAnswer;
}

/** The answer's browser with what `extra` changes. */
const browser = (extra: Record<string, unknown>) => ({ ...answer().browser, ...extra });

// AN ANSWER IS READ ONLY WHILE EVERY CLOSED VALUE IN IT IS ON ITS LIST, "" only
// where the engine sends it for none, a check-in and a browser each an object
// or null, and its `v` a version up to this build's: anything else is a newer
// build's, and is refused whole rather than worded as the nearest known value.
//
// Mutation: let an outcome be "", or drop the version's bound, and this names
// the case.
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
  ];
  for (const [what, extra, readable] of cases) {
    expect(readableAnswer(answer(extra)), what).toBe(readable);
  }
});

// THE EXECUTORS ROW'S WORD IS READ AS ITS LIST TOO: a verdict a newer build
// records is not one this build has a word for.
test("a row's verdict is read only when it is one this build knows", () => {
  expect(readableVerdict("ready")).toBe(true);
  expect(readableVerdict("withheld")).toBe(true);
  expect(readableVerdict("partial")).toBe(false);
  expect(readableVerdict("")).toBe(false);
});
