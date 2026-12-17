/**
 * What a run's box card says of its job's browser.
 *
 * The words are the engine's rules, said to the person reading the run: a
 * withheld browser's rule and what to change, and a ready one's Chromium and
 * what its box claims of it. Every figure in them is a copy the engine holds.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

import {
  BROWSER_CHROMIUM_BUILDS,
  BROWSER_CHROMIUM_SANDBOXES,
  BROWSER_ENSURE_TIMEOUT_MS,
  BROWSER_MIN_NODE_MAJOR,
  BROWSER_MIN_NPM_MAJOR,
  BROWSER_RUN_STATES,
  BROWSER_SUPERVISOR_PRESENCES,
  BROWSER_VIEW_OUTCOMES,
  BROWSER_WITHHELD_REASONS,
} from "~/contract/browser.ts";
import type { ExecutorBrowserAnswer } from "~/protocol/index.ts";
import { BrowserState, browserWords, type BrowserRowState } from "./BrowserState.tsx";
import { SHORTENED } from "./address.ts";
import {
  ASKING_WORDS,
  BUILD_CLAIMS,
  CAUSE_WORDS,
  HALTED_WORDS,
  KEPT_WORDS,
  LAUNCHING_WORDS,
  MALFORMED_WORDS,
  NO_BROWSER_WORDS,
  OUTCOME_WORDS,
  OUTDATED_CLAIM,
  PANEL_ACTIONS,
  PANEL_PRESENCE_WORDS,
  PANEL_TITLE,
  PRESENCE_WORDS,
  REASON_CLAUSES,
  RECONNECTING_WORDS,
  REFUSED_WORDS,
  RUN_STATE_WORDS,
  SANDBOX_CLAIMS,
  SILENT_BOX_WORDS,
  STREAM_WORDS,
  TAB_WORDS,
  UNLEARNED_WORDS,
  UNREADABLE_ANSWER,
  notRunningWords,
} from "./words.ts";

afterEach(cleanup);

/** An answer for a ready browser, with what `extra` changes. */
function answer(extra: Partial<ExecutorBrowserAnswer> = {}): ExecutorBrowserAnswer {
  return {
    v: 1,
    turn_id: "turn-1",
    launch_id: "job-1",
    outcome: "ready",
    status: "",
    node: "",
    floor: 153,
    browser: {
      state: "ready",
      reason: "",
      cause: "",
      chromium: "158.0.8127.18",
      chromium_major: 158,
      build: "expected",
      sandbox: "required",
      outdated: false,
    },
    running: "running",
    checkin: { connected: true, supervisor: "answering", since: "2026-06-15T12:00:00Z" },
    relay_seen: "2026-06-15T12:00:05Z",
    watchers: [],
    watchers_more: 0,
    control: null,
    may_control: false,
    ...extra,
  };
}

type BrowserRecord = NonNullable<ExecutorBrowserAnswer["browser"]>;

/** base with what `extra` changes, as a newer build may send it: values this
 *  build's types do not allow. */
function sentByNewer(base: ExecutorBrowserAnswer, extra: Record<string, unknown>) {
  return { ...base, ...extra } as unknown as ExecutorBrowserAnswer;
}

/** A withheld browser's answer, for reason and cause. */
function withheld(
  reason: BrowserRecord["reason"],
  cause: BrowserRecord["cause"] = "",
): ExecutorBrowserAnswer {
  return answer({
    outcome: "withheld",
    running: "",
    checkin: null,
    relay_seen: null,
    browser: {
      state: "withheld",
      reason,
      cause,
      chromium: "",
      chromium_major: 0,
      build: "",
      sandbox: "",
      outdated: false,
    },
  });
}

// BEFORE AN ANSWER, AND FOR A READER NOTHING IS ASKED FOR, THE ROW'S WORD: a
// reader the run's body is withheld from is told whether there is a browser,
// never why one was withheld.
test("a browser with no answer is the row's own word", () => {
  expect(browserWords("ready", null)).toBe("Ready");
  expect(browserWords("withheld", null)).toBe("Withheld");
  render(<BrowserState row="withheld" state={null} />);
  expect(screen.getByText("Withheld")).toBeTruthy();
});

// A READY BROWSER IS NAMED BY ITS CHROMIUM, with every claim its box makes of
// it said as the box's: a build this Crewlet has not tested, its own sandbox
// waived, and older than the build this Crewlet's Playwright expects — the
// engine's `browser.Outdated`, never a claim about security releases.
//
// Mutation: drop a claim, and the waived sandbox goes unsaid.
test("a ready browser says its Chromium and every claim its box makes", () => {
  expect(browserWords("ready", answer())).toBe("Ready · Chromium 158.0.8127.18");
  const claimed = answer({
    browser: { ...answer().browser!, build: "untested", sandbox: "waived", outdated: true },
  });
  expect(browserWords("ready", claimed)).toBe(
    "Ready · Chromium 158.0.8127.18, a build this Crewlet has not tested, its own sandbox " +
      "waived, older than the build this Crewlet's Playwright expects",
  );
  expect(OUTDATED_CLAIM).not.toMatch(/security/);
});

// A READY BROWSER WHOSE SUPERVISOR IS ABSENT SAYS SO: the relay keeps checking
// in, so the outcome stays `ready`, and "Ready" alone would hide that nothing
// in the box keeps the browser running. One that crashed says that too, and an
// absent supervisor is said in place of what the browser is doing.
//
// Mutation: read the outcome alone, and the row says "Ready"; read the run
// state first, and the crashed browser's supervisor goes unsaid.
test("a ready browser says when its supervisor is absent or it crashed", () => {
  const unsupervised = answer({
    checkin: { connected: false, supervisor: "absent", since: "2026-06-15T12:00:00Z" },
  });
  expect(browserWords("ready", unsupervised)).toBe(
    "Ready, its supervisor not answering · Chromium 158.0.8127.18",
  );
  expect(browserWords("ready", answer({ running: "crashed_out" }))).toBe(
    `Ready, ${RUN_STATE_WORDS.crashed_out} · Chromium 158.0.8127.18`,
  );
  expect(browserWords("ready", { ...unsupervised, running: "crashed_out" })).toBe(
    "Ready, its supervisor not answering · Chromium 158.0.8127.18",
  );
});

/** A ready browser's row with nothing said beside its outcome or its Chromium. */
const READY = "Ready · Chromium 158.0.8127.18";

/**
 * Every value on list but unsaid is said: words holds words for it, and the
 * row of the answer answerFor makes of it says them where saying puts them.
 * unsaid has none, and its row is [READY].
 */
function saidAllBut<K extends string>(
  list: readonly K[],
  words: Record<K, string>,
  unsaid: K,
  answerFor: (value: K) => ExecutorBrowserAnswer,
  saying: (words: string) => string,
) {
  for (const value of list) {
    expect(words[value], value).toMatch(value === unsaid ? /^$/ : /\S/);
    expect(browserWords("ready", answerFor(value)), value).toBe(
      value === unsaid ? READY : saying(words[value]),
    );
  }
}

// EVERY BUILD, SANDBOX, PRESENCE AND RUN STATE IS SAID BUT THE ONE A READY
// BROWSER NEEDS NO WORD FOR: the build this Crewlet's Playwright expects, a
// required sandbox, a supervisor that answers and a running browser say
// nothing, and the row says every other value on their lists in its table's
// words, so a value the engine adds and the contract copies is worded and said
// rather than drawn as nothing.
//
// Mutation: give BROWSER_CHROMIUM_SANDBOXES a value SANDBOX_CLAIMS lacks, word
// `waived` "", or word a new sandbox while the row compares with `waived`
// alone, and this names it.
test("every build, sandbox, presence and run state is said but the one that needs no word", () => {
  const ready = answer();
  const claimed = (claim: string) => `${READY}, ${claim}`;
  const beside = (state: string) => `Ready, ${state} · Chromium 158.0.8127.18`;
  saidAllBut(
    BROWSER_CHROMIUM_BUILDS,
    BUILD_CLAIMS,
    "expected",
    (build) => answer({ browser: { ...ready.browser!, build } }),
    claimed,
  );
  saidAllBut(
    BROWSER_CHROMIUM_SANDBOXES,
    SANDBOX_CLAIMS,
    "required",
    (sandbox) => answer({ browser: { ...ready.browser!, sandbox } }),
    claimed,
  );
  saidAllBut(
    BROWSER_SUPERVISOR_PRESENCES,
    PRESENCE_WORDS,
    "answering",
    (supervisor) => answer({ checkin: { ...ready.checkin!, supervisor } }),
    beside,
  );
  saidAllBut(
    BROWSER_RUN_STATES,
    RUN_STATE_WORDS,
    "running",
    (running) => answer({ running }),
    beside,
  );
});

// A WITHHELD BROWSER SAYS THE RULE IT BROKE AND WHAT TO CHANGE: its reason's
// clause after "This box cannot run the agent's browser:", then its cause's
// words where the reader can act on them.
//
// Mutation: drop the cause's words, and the npm the box lacks is not said.
test("a withheld browser says its rule and what to change", () => {
  expect(browserWords("withheld", withheld("playwright_missing", "npm_too_old"))).toBe(
    "Withheld. This box cannot run the agent's browser: a browser needs the Playwright " +
      `release this Crewlet locks installed in the box. Install npm ${BROWSER_MIN_NPM_MAJOR} or newer.`,
  );
  expect(browserWords("withheld", withheld("cell_not_container"))).toBe(
    "Withheld. This box cannot run the agent's browser: a browser runs only in a container or kubernetes box.",
  );
});

// EVERY REASON'S CLAUSE STATES ITS RULE, in a form that reads after "This box
// cannot run the agent's browser:": lower case, no full stop, and naming no
// other cell. `host_network`'s causes have no words: its clause is the rule,
// true for each of them, `unchecked` among them, and the docs name each cause.
test("every reason's clause reads after the box's sentence and names no other cell", () => {
  for (const reason of BROWSER_WITHHELD_REASONS) {
    const clause = REASON_CLAUSES[reason];
    expect(clause, reason).toMatch(/^[a-z]/);
    expect(clause, reason).not.toMatch(/[.!?]$/);
    expect(clause, reason).not.toMatch(/\bdirect\b/);
  }
  expect(REASON_CLAUSES.cell_not_container).toContain("container or kubernetes box");
  for (const cause of [
    "another_kernel",
    "loopback",
    "gateway",
    "host_alias",
    "rootless_gateway",
    "proxy",
    "unchecked",
  ] as const) {
    expect(CAUSE_WORDS[cause], cause).toBe("");
  }
});

// EVERY FIGURE IN THE WORDS IS ONE THE ENGINE HOLDS: Node.js, npm and the
// ensure bound, each a copy a Go gate holds to the engine's own value, and the
// panel's fixed words name none at all (what it says of a floor or a node it
// reads off the answer). A figure nothing holds would go on being said after
// the engine changed it.
//
// Mutation: say Chromium's 25 s start in `timeout`'s words, or a stall's 30 s
// in a panel word, a figure no copy here holds, and this names it.
test("every figure the words say is one the engine holds", () => {
  const held = [
    String(BROWSER_MIN_NODE_MAJOR),
    String(BROWSER_MIN_NPM_MAJOR),
    String(BROWSER_ENSURE_TIMEOUT_MS / 60_000),
  ];
  const words = [
    ...Object.values(REASON_CLAUSES),
    ...Object.values(CAUSE_WORDS),
    ...Object.values(OUTCOME_WORDS),
    ...Object.values(RUN_STATE_WORDS),
    ...Object.values(PRESENCE_WORDS),
    ...Object.values(BUILD_CLAIMS),
    ...Object.values(SANDBOX_CLAIMS),
    OUTDATED_CLAIM,
    UNREADABLE_ANSWER,
    PANEL_TITLE,
    ...Object.values(PANEL_ACTIONS),
    ASKING_WORDS,
    LAUNCHING_WORDS,
    ...Object.values(PANEL_PRESENCE_WORDS),
    ...Object.values(KEPT_WORDS),
    ...Object.values(SILENT_BOX_WORDS),
    ...["replaced", "ended", "", "resumed"].map(notRunningWords),
    NO_BROWSER_WORDS,
    RECONNECTING_WORDS,
    ...Object.values(HALTED_WORDS),
    MALFORMED_WORDS,
    UNLEARNED_WORDS,
    ...Object.values(STREAM_WORDS),
    REFUSED_WORDS,
    ...Object.values(TAB_WORDS),
    SHORTENED,
  ];
  for (const word of words) {
    let rest = word;
    for (const figure of held) rest = rest.replaceAll(figure, "");
    expect(rest, word).not.toMatch(/\d/);
  }
  expect(REASON_CLAUSES.node_missing).toContain(`Node.js ${BROWSER_MIN_NODE_MAJOR}`);
  expect(REASON_CLAUSES.ensure_timeout).toContain(`${BROWSER_ENSURE_TIMEOUT_MS / 60_000} minutes`);
});

// EVERY OUTCOME HAS ITS WORDS, with the floor a browser is below read off the
// answer beside it.
test("every outcome is said, with what its answer names", () => {
  for (const outcome of BROWSER_VIEW_OUTCOMES) {
    expect(browserWords("ready", answer({ outcome })), outcome).toMatch(/\S/);
  }
  expect(browserWords("ready", answer({ outcome: "live_view_unavailable", floor: 153 }))).toBe(
    "Ready, with no live view below Chromium 153 · Chromium 158.0.8127.18",
  );
});

// A HOLDER THAT DID NOT ANSWER IS NAMED, and a seat no node could be asked
// about says that no node is answering for it: an answer naming no node is a
// seat nothing holds, or one whose lease could not be read, never a node that
// was asked and kept silent.
//
// Mutation: say "No answer from the seat's node" where no node is named, and
// this names it.
test("a silent holder is named, and a seat no node was asked about says so", () => {
  const silent = { outcome: "owner_silent", running: "", checkin: null, relay_seen: null } as const;
  expect(browserWords("ready", answer({ ...silent, node: "node-b" }))).toBe(
    "No answer from node-b, which holds the seat",
  );
  expect(browserWords("ready", answer({ ...silent, node: "" }))).toBe(
    "No node is answering for the seat right now",
  );
});

// AN ANSWER THIS BUILD CANNOT READ IS NEVER WORDED AS ONE IT CAN: through a
// rolling upgrade a newer node records a reason, decides an outcome or sends a
// version this bundle was built before, and a word looked up for one is
// `undefined`. Each closed value the card reads is checked, and a value off its
// list leaves the row's own word and the sentence telling the reader to reload.
//
// Mutation: word an answer without `readableAnswer`, and the unknown reason
// reads "browser: undefined." and the unknown outcome as nothing.
test("an answer holding a value this build does not know is the row's word and a reload", () => {
  const ready = answer();
  const held = withheld("node_missing", "not_on_path");
  const cases: [string, BrowserRowState, ExecutorBrowserAnswer][] = [
    [
      "reason",
      "withheld",
      sentByNewer(held, { browser: { ...held.browser, reason: "kernel_old" } }),
    ],
    ["cause", "withheld", sentByNewer(held, { browser: { ...held.browser, cause: "kernel" } })],
    ["outcome", "ready", sentByNewer(ready, { outcome: "streaming" })],
    ["run state", "ready", sentByNewer(ready, { running: "sleeping" })],
    [
      "presence",
      "ready",
      sentByNewer(ready, { checkin: { ...ready.checkin, supervisor: "away" } }),
    ],
    ["verdict", "ready", sentByNewer(ready, { browser: { ...ready.browser, state: "partial" } })],
    ["build", "ready", sentByNewer(ready, { browser: { ...ready.browser, build: "patched" } })],
    ["sandbox", "ready", sentByNewer(ready, { browser: { ...ready.browser, sandbox: "relaxed" } })],
    ["version", "ready", sentByNewer(ready, { v: 2 })],
  ];
  for (const [what, row, state] of cases) {
    expect(browserWords(row, state), what).toBe(`${OUTCOME_WORDS[row]}. ${UNREADABLE_ANSWER}`);
  }
  render(<BrowserState row="withheld" state={cases[0]![2]} />);
  expect(
    screen.getByText("Withheld. This version of the dashboard cannot say more: reload the page."),
  ).toBeTruthy();
});

// A ROW'S WORD IS READ AS A VERDICT: one this build does not know, even one
// that names an outcome, has no word of its own, so the row says only that
// this version of the dashboard cannot say more, never nothing or another
// list's word.
//
// Mutation: look the row's word up unchecked, and `launching` reads as that
// outcome's "Starting with its job".
test("a row's word this build does not know as a verdict is a reload", () => {
  for (const word of ["partial", "launching"]) {
    const row = word as unknown as BrowserRowState;
    expect(browserWords(row, null), word).toBe(UNREADABLE_ANSWER);
    expect(browserWords(row, sentByNewer(answer(), { v: 2 })), word).toBe(UNREADABLE_ANSWER);
  }
});
