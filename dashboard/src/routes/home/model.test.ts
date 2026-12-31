/**
 * The landing screen's sentences and its arithmetic, over values.
 *
 * The one failure these guard is prose that reads wrong the day a number is
 * zero or one: "0 agents are working", "1 conditions need", a "+0%" delta over
 * a window nothing happened in. Each clause is exercised at none, one and many.
 */

import { describe, expect, test } from "vitest";
import type {
  AgentRow,
  BudgetWindow,
  FeedEntry,
  FeedScheduleRun,
  WorkFlowPoint,
} from "~/protocol/index.ts";
import {
  budgetCaption,
  completedIn,
  crewOf,
  crewParts,
  deltaWords,
  FEED_FILTERS,
  flowPoints,
  mergePages,
  rangeOf,
  rangeSince,
  scheduleVerb,
  sentenceText,
  statusSentence,
  surfaceName,
  inProgressParts,
  joinParts,
  troubleParts,
  waitingOf,
} from "./model.ts";
import { seatDecisionsFor } from "~/lib/decisions.ts";
import { degradationOf } from "~/app/frame/StateBar.tsx";

const base = {
  company: "Nimbus",
  known: true,
  connected: true,
  authRejected: false,
  configured: true,
  posture: "converged",
  draining: false,
  nodes: 3,
  waiting: null,
  conditions: 0,
  working: 0,
};

describe("the status sentence", () => {
  test("claims nothing before the org's first state, and still says a frame or node condition", () => {
    expect(statusSentence({ ...base, known: false })).toBeNull();
    expect(sentenceText(statusSentence({ ...base, known: false, posture: "shed" }))).toMatch(
      /released its seats/,
    );
    expect(sentenceText(statusSentence({ ...base, known: true }))).toMatch(/^Nimbus is running/);
  });

  test("never says nothing needs a decision over an answer that could not account for everything", () => {
    const text = sentenceText(
      statusSentence({
        ...base,
        waiting: { count: 0, floor: false, oldestAt: null, partial: true },
      }),
    );
    expect(text).not.toMatch(/nothing needs your decision/i);
    expect(text).toMatch(/^Nimbus is running on 3 nodes\./);
  });

  test("never prints a zero or a wrong plural", () => {
    expect(
      sentenceText(
        statusSentence({
          ...base,
          waiting: { count: 0, floor: false, oldestAt: null, partial: false },
        }),
      ),
    ).toBe(
      "Nimbus is running on 3 nodes. Nothing needs your decision, and no agents are working right now.",
    );
    expect(
      sentenceText(
        statusSentence({
          ...base,
          waiting: { count: 1, floor: false, oldestAt: null, partial: false },
          conditions: 1,
          working: 1,
        }),
      ),
    ).toBe(
      "Nimbus is running on 3 nodes. 1 decision is waiting on you, 1 condition needs a look, and 1 agent is working right now.",
    );
    expect(
      sentenceText(
        statusSentence({
          ...base,
          nodes: 1,
          waiting: { count: 3, floor: false, oldestAt: null, partial: false },
          conditions: 2,
          working: 4,
        }),
      ),
    ).toBe(
      "Nimbus is running on 1 node. 3 decisions are waiting on you, 2 conditions need a look, and 4 agents are working right now.",
    );
    // EVERY CLAUSE AT NONE, ONE AND MANY — the fleet's own included: a
    // presence read that counted nobody is not "running on 0 nodes".
    for (const n of [0, 1, 2, 3, 4]) {
      for (const nodes of [0, 1, 2, 3]) {
        const text = sentenceText(
          statusSentence({
            ...base,
            nodes,
            waiting: { count: n, floor: false, oldestAt: null, partial: false },
            conditions: n,
            working: n,
          }),
        );
        expect(text).not.toMatch(/\b0 /);
        expect(text).not.toMatch(/\b1 (decisions|conditions|agents|nodes)\b/);
        expect(text).not.toMatch(/\b1 condition need\b|\b[2-9] conditions needs\b/);
        expect(text).not.toMatch(/\b[2-9] node\b/);
      }
    }
  });

  test("weights the decisions figure, and only it", () => {
    const runs = statusSentence({
      ...base,
      waiting: { count: 3, floor: false, oldestAt: null, partial: false },
      working: 4,
    })!;
    expect(runs.filter((r) => r.strong).map((r) => r.text)).toEqual(["3 decisions"]);
  });

  test("a capped count is a floor, and plural", () => {
    expect(
      sentenceText(
        statusSentence({
          ...base,
          waiting: { count: 1, floor: true, oldestAt: null, partial: false },
        }),
      ),
    ).toContain("1+ decisions are waiting on you");
  });

  test("says nothing about decisions for a reader nobody bound", () => {
    expect(sentenceText(statusSentence({ ...base, working: 2 }))).toBe(
      "Nimbus is running on 3 nodes. 2 agents are working right now.",
    );
  });

  // NO COUNT IS A CLAIM BEFORE THE FIRST STATE: the rows arrive with the org's
  // snapshot, and before it the sentence said no agent was working.
  test("says nothing about who is working before the first state arrives", () => {
    expect(sentenceText(statusSentence({ ...base, working: null }))).toBe(
      "Nimbus is running on 3 nodes.",
    );
  });

  // ONE PLACE SAYS A FRAME CONDITION: whatever the frame's state bar says,
  // the sentence leaves to it, and it never claims a state over one.
  test("the sentence is silent exactly where the frame's bar speaks", () => {
    const cases = [
      { authRejected: true },
      { connected: false },
      { connected: false, everConnected: false },
      { configured: false },
      {},
    ];
    for (const over of cases) {
      const bar = degradationOf({
        authRejected: false,
        connected: true,
        configured: true,
        onSignIn: () => undefined,
        onConfig: () => undefined,
        ...over,
      });
      const said = sentenceText(statusSentence({ ...base, ...over }));
      expect(said === "", JSON.stringify(over)).toBe(bar !== null);
    }
  });

  test("a node condition the frame does not carry takes the sentence over", () => {
    expect(sentenceText(statusSentence({ ...base, posture: "shed" }))).toMatch(
      /released its seats/,
    );
    expect(sentenceText(statusSentence({ ...base, draining: true }))).toMatch(
      /this node is draining/,
    );
  });

  test("an unknown fleet size is not written as a number", () => {
    expect(sentenceText(statusSentence({ ...base, nodes: undefined }))).toMatch(
      /^Nimbus is running\. /,
    );
    expect(sentenceText(statusSentence({ ...base, nodes: 0 }))).toMatch(/^Nimbus is running\. /);
  });

  test("a condition that needs a look says where it is", () => {
    const runs = statusSentence({ ...base, conditions: 1, conditionsHref: "#/inbox/condition/x" })!;
    const clause = runs.find((r) => r.text.includes("needs a look"));
    expect(clause?.href).toBe("#/inbox/condition/x");
    expect(runs.filter((r) => r.href)).toHaveLength(1);
  });
});

describe("the figures", () => {
  const day = (completed: number, active = 0): WorkFlowPoint => ({
    window: "2026-09-01",
    start: "",
    end: "",
    not_started: 0,
    active,
    done: 0,
    closed: 0,
    completed,
  });

  test("the window and the window before it", () => {
    const points = [1, 2, 3, 4, 5, 6, 7, 10, 10, 10, 10, 10, 10, 10].map((n) => day(n));
    expect(completedIn(points, 7)).toEqual({ current: 70, previous: 28 });
    expect(completedIn(points, 1)).toEqual({ current: 10, previous: 10 });
    expect(completedIn(points.slice(-10), 7).previous).toBeNull();
    expect(flowPoints(rangeOf("30d"))).toBe(60);
    expect(flowPoints(rangeOf("today"))).toBe(14);
    expect(rangeOf("bogus").value).toBe("7d");
  });

  test("a delta is signed, and absent where there is nothing to compare", () => {
    expect(deltaWords(46, 41, true)).toBe("+12%");
    expect(deltaWords(18, 22, false)).toBe("−4");
    expect(deltaWords(5, 0, true)).toBe("+5");
    expect(deltaWords(5, null, true)).toBeNull();
  });

  test("a sub-line names only the parts with somebody in them", () => {
    const row = (activity: AgentRow["activity"]): AgentRow => ({
      id: activity ?? "",
      agent_id: activity ?? "",
      role: "r",
      activity,
    });
    const crew = crewOf([row("working"), row("working"), row("needs"), row("idle")]);
    expect(crew).toEqual({ working: 2, needs: 1, stopped: 0, paused: 0, idle: 1, total: 4 });
    expect(joinParts(crewParts(crew))).toBe("1 waiting · 1 idle");
    // A PAUSED SEAT IS SAID TO BE PAUSED, as its badge says, and never
    // counted among the seats a fault stopped.
    const stopped = (reason: "paused" | "provider"): AgentRow => ({
      ...row("stopped"),
      stopped_reason: reason,
    });
    const halted = crewOf([stopped("paused"), stopped("provider"), stopped("provider")]);
    expect(halted).toMatchObject({ stopped: 3, paused: 1 });
    expect(joinParts(crewParts(halted))).toBe("1 paused · 2 stopped");
    // A PAUSE COUNTS FROM THE MOMENT IT IS TAKEN, a turn still finishing or an
    // executor still asking included, so the tile's parts add up to its total.
    const pause = { by: "jane", by_kind: "human", at: "2026-01-01T11:48:00Z", stop_running: false };
    const pausing = crewOf([
      { ...row("working"), paused: pause },
      { ...row("needs"), paused: pause },
      row("working"),
    ]);
    expect(pausing).toEqual({ working: 1, needs: 0, stopped: 2, paused: 2, idle: 0, total: 3 });
    expect(joinParts(crewParts(pausing))).toBe("2 paused");
    expect(joinParts(crewParts(crewOf([])))).toBe("No agent seats in the chart");
    expect(troubleParts({ blocked: 2, overdue: 0 })).toEqual(["2 blocked"]);
    expect(troubleParts({ blocked: 0, overdue: 0 })).toEqual([]);
    // THE PARTS ARE WHOLE FACTS, so a narrow tile breaks between them.
    expect(inProgressParts(rangeOf("7d"), ["2 blocked", "1 overdue"])).toEqual([
      "vs 7 days ago",
      "2 blocked",
      "1 overdue",
    ]);
    expect(inProgressParts(rangeOf("30d"), [])).toEqual(["vs 30 days ago"]);
    expect(inProgressParts(null, [])).toEqual([]);
  });

  test("the budget caption is the week's and says when it resets", () => {
    const week: BudgetWindow = {
      period: "week",
      window: "2026-W39",
      starts_at: "2026-09-21T00:00:00Z",
      resets_at: "2026-09-28T00:00:00Z",
      used: 630,
      limit: 1000,
      state: "ok",
    };
    expect(joinParts(budgetCaption(week, "UTC"))).toBe("63% of this week's budget · resets Mon");
    expect(joinParts(budgetCaption({ ...week, state: "refusing" }, "UTC"))).toBe(
      "This week's budget is spent · resets Mon",
    );
  });

  // THE COMPANY'S CLOCK WHERE THIS BROWSER CANNOT READ IT is UTC, as every
  // reading of it is (`companyDay.ts`'s companyZone), and so is a company with no
  // zone, as the engine reads one: the weekday is the day Company › Budgets
  // names for the same reset, never the browser's own (the suite's Berlin).
  test("the reset's weekday is read in UTC where the company's zone cannot be", () => {
    const week: BudgetWindow = {
      period: "week",
      window: "2026-W43",
      starts_at: "2026-10-18T23:30:00Z",
      // A Sunday in UTC, and already Monday in Berlin.
      resets_at: "2026-10-25T23:30:00Z",
      used: 630,
      limit: 1000,
      state: "ok",
    };
    for (const zone of ["Not/AZone", "", undefined]) {
      expect(joinParts(budgetCaption(week, zone))).toBe("63% of this week's budget · resets Sun");
    }
  });

  // A STOPPED SEAT WAITS ON A READER ONLY WHERE THEY CAN TAKE A WAY OUT:
  // raise the ceiling (a `/config` write — `mayChangeConfig`: Admin
  // and, on a managed document, one of its writers — or a seat's own window
  // its lead may raise) or hand the item on (`update_work_item`, and only with
  // a task to hand: another tracker's item is none).
  test("a stopped seat is the reader's decision only where they can act on it", () => {
    const on = (backend: string) => ({
      row: { role: "SWE", turns: [{ work_item: { backend, id: "t-1", key: "ENG-1" } }] } as never,
    });
    const onItem = on("native");
    const theirs = on("desk");
    const between = { row: { role: "DevRel" } as never };
    const configurer = { configWrite: true, acts: [] };
    const reassigner = { configWrite: false, acts: ["update_work_item"] };
    const neither = { configWrite: false, acts: ["comment_on_work_item"] };
    expect(seatDecisionsFor([onItem, between], configurer)).toEqual({
      mine: [onItem, between],
      others: [],
    });
    expect(seatDecisionsFor([onItem, theirs, between], reassigner)).toEqual({
      mine: [onItem],
      others: [theirs, between],
    });
    expect(seatDecisionsFor([onItem, between], neither)).toEqual({
      mine: [],
      others: [onItem, between],
    });
    // A LEAD RAISES THEIR OWN SEAT'S CEILING, and not the company's: a seat
    // stopped by its own window is the lead's decision, one stopped by the
    // company's is not.
    const own = {
      row: { role: "SWE", handle: "swe" } as never,
      window: { period: "day", state: "refusing" } as never,
    };
    const company = { row: { role: "SWE", handle: "swe" } as never, window: undefined };
    const elsewhere = { ...own, row: { role: "PM", handle: "pm" } as never };
    expect(seatDecisionsFor([own, company, elsewhere], neither, new Set(["swe"]))).toEqual({
      mine: [own],
      others: [company, elsewhere],
    });
  });

  test("what waits is the engine's count plus the stopped seats, oldest of all", () => {
    const waiting = waitingOf(
      {
        handle: "jane",
        items: [],
        total: 2,
        answerable: 0,
        more: false,
        capped: false,
        oldest_at: "2026-09-22T10:00:00Z",
      },
      [{ at: "2026-09-22T08:00:00Z" }],
      false,
    );
    expect(waiting).toEqual({
      count: 3,
      floor: false,
      oldestAt: "2026-09-22T08:00:00Z",
      partial: false,
    });
    expect(waitingOf(null, [], false)).toBeNull();
  });
});

describe("the feed", () => {
  // AN EMPTY FILTER SAYS WHAT IT IS FOR: one hint shared by every filter read
  // as if the whole feed were empty.
  test("every filter says in its own words what would show under it", () => {
    const hints = FEED_FILTERS.map((f) => f.hint);
    const titles = FEED_FILTERS.map((f) => f.empty);
    expect(new Set(hints).size).toBe(FEED_FILTERS.length);
    expect(new Set(titles).size).toBe(FEED_FILTERS.length);
  });

  const run = (over: Partial<FeedScheduleRun> = {}): FeedScheduleRun => ({
    scope_type: "role",
    scope_id: "pm",
    name: "backlog-sweep",
    target: "pm",
    outcome: "fired",
    runs: 1,
    ...over,
  });

  test("a tick nobody ran never reads as a run", () => {
    expect(scheduleVerb(run())).toBe("ran");
    expect(scheduleVerb(run({ runs: 12 }))).toBe("ran 12 times");
    for (const outcome of ["skipped_catchup", "skipped_paused", "skipped_held", "something_new"]) {
      for (const runs of [1, 3]) {
        expect(scheduleVerb(run({ outcome, runs }))).not.toMatch(/\bran\b/);
      }
    }
    expect(scheduleVerb(run({ outcome: "skipped_catchup" }))).toBe("skipped a missed tick");
    expect(scheduleVerb(run({ outcome: "skipped_catchup", runs: 3 }))).toBe(
      "skipped 3 missed ticks",
    );
    expect(scheduleVerb(run({ outcome: "skipped_held" }))).toBe(
      "skipped a tick while the company was on hold",
    );
  });

  test("a schedule's runs split across a page boundary are one row", () => {
    const entry = (at: string, over: Partial<FeedScheduleRun> = {}): FeedEntry => ({
      kind: "schedule",
      at,
      schedule: run(over),
    });
    const rows = mergePages([
      {
        complete: true,
        rows: [
          { kind: "completed", at: "2026-09-22T10:00:00Z", work: undefined },
          entry("2026-09-22T09:50:00Z", { runs: 4, since: "2026-09-22T09:20:00Z" }),
        ],
      },
      {
        complete: true,
        rows: [
          entry("2026-09-22T09:10:00Z", { runs: 2, since: "2026-09-22T09:00:00Z" }),
          entry("2026-09-22T08:50:00Z", { target: "cto" }),
        ],
      },
    ]);
    expect(rows).toHaveLength(3);
    expect(rows[1]!.schedule).toMatchObject({ runs: 6, since: "2026-09-22T09:00:00Z" });
    expect(rows[1]!.at).toBe("2026-09-22T09:50:00Z");
    expect(rows[2]!.schedule?.target).toBe("cto");
  });
});

// HOME'S WINDOW OPENS ON A COMPANY MIDNIGHT: today's for Today, and the
// range's length less one day before it otherwise, the days the day series'
// last points count.
test("Home's window opens on the company's midnight of its first day", () => {
  const now = Date.parse("2026-09-22T09:00:00Z"); // 11:00 in Berlin
  expect(new Date(rangeSince(rangeOf("today"), now, "Europe/Berlin")).toISOString()).toBe(
    "2026-09-21T22:00:00.000Z",
  );
  expect(new Date(rangeSince(rangeOf("7d"), now, "Europe/Berlin")).toISOString()).toBe(
    "2026-09-15T22:00:00.000Z",
  );
  expect(new Date(rangeSince(rangeOf("30d"), now, "")).toISOString()).toBe(
    "2026-08-24T00:00:00.000Z",
  );
});

// A CHAT IS NAMED AS ITS OWN PEOPLE CALL IT: an installed one's connection may be called
// anything, and the engine tells its title of the chat the company is on.
test("a task says the chat it came from by its title", () => {
  const lounge = { name: "team_talk", title: "Acme Lounge" };
  expect(surfaceName("team_talk", lounge)).toBe("Acme Lounge");
  expect(surfaceName("slack", lounge)).toBe("Slack");
  expect(surfaceName("team_talk", null)).toBe("Team talk");
  expect(surfaceName("chatlet", null)).toBe("Chatlet");
});
