/**
 * What the Advisor's page draws, read off the engine's answers: the strip the
 * page chooses from the snapshot's stats, the charts over days drawn over
 * time, each press routed by its kind, and the finding that explains a figure.
 */

import { expect, test } from "vitest";
import type {
  AdvisorAction,
  AdvisorKeptFinding,
  AdvisorSnapshot,
  AdvisorStat,
} from "~/protocol/advisorFindings.ts";
import { barRows, deltaOf, figure } from "./Numbers.tsx";
import {
  actionView,
  chartColumns,
  chartShape,
  draftsIssue,
  explainer,
  findingView,
  firstSentence,
  pageActions,
  rowActions,
  snapshotView,
  stripOf,
  withoutSubject,
} from "./view.ts";

const stat = (
  key: string,
  value: number,
  unit: AdvisorStat["unit"],
  was: number | null = null,
): AdvisorStat => ({
  key,
  label: key,
  value,
  unit,
  was,
  better: "down",
});

const snapshot = (
  stats: AdvisorStat[],
  charts: AdvisorSnapshot["charts"] = [],
): AdvisorSnapshot => ({
  as_of: "2026-11-20T06:00:00Z",
  run_id: null,
  range: { from: "2026-11-14T00:00:00Z", to: "2026-11-20T06:00:00Z", days: 7 },
  stats,
  charts,
  unread: [],
});

function finding(patch: Partial<AdvisorKeptFinding> = {}): AdvisorKeptFinding {
  return {
    id: "f-1",
    key: "k",
    class: "wake.noop_share",
    source: "rule",
    actor: "owner",
    area: "wakes",
    severity: "costs",
    subject: { kind: "seat", id: "pm", name: "Agent PM", seat: "pm", unit: "", schedule: "" },
    alarm: null,
    title: "An agent was woken for turns that changed nothing.",
    why: "Most of its turns moved no work. Each one costs tokens.",
    item: "",
    names: [],
    path: "",
    entries: null,
    explanation: null,
    look: null,
    state: "open",
    close_reason: null,
    ineffective: null,
    snoozed_until: null,
    opened_at: "2026-11-19T08:00:00Z",
    last_confirmed_at: "2026-11-20T04:00:00Z",
    closed_at: null,
    effect_due_at: null,
    alone: false,
    confirmed: "fresh",
    revision: 1,
    seen_before: 0,
    impact: null,
    evidence: { window: { from: "", to: "" }, facts: [], records: [] },
    fix: { kind: "none", sentence: "Nothing to send.", options: [] },
    headline: "Agent PM wasted 124 of 185 turns.",
    stats: [],
    chart: null,
    seats: [],
    actions: { primary: null, secondary: [] },
    premise_checked_at: null,
    ...patch,
  };
}

const action = (patch: Partial<AdvisorAction>): AdvisorAction => ({
  kind: "open",
  label: "Open",
  option: null,
  items: null,
  to: null,
  page: null,
  target: null,
  setting: null,
  url: null,
  question: null,
  ...patch,
});

// THE ENGINE STATES THE NUMBERS; THE PAGE CHOOSES THE STRIP: four a row, the
// hours work stood still as one figure with its parts, and a figure the
// snapshot does not carry said as not measured, never as a zero.
test("the strip is four figures from the snapshot, flow hours summed with their parts", () => {
  const strip = stripOf(
    snapshot([
      stat("open_items", 40, "items", 30),
      stat("wait_hours", 29.2, "hours", 10),
      stat("held_hours", 4.25, "hours", 2),
      stat("blocked_hours", 2, "hours", 1),
      stat("pickup_wait_minutes", 12, "minutes"),
      stat("turns", 440, "turns"),
      stat("wasted_turns_percent", 62, "percent", 50),
      stat("tokens_per_turn", 1150, "tokens", 500),
    ]),
  );
  expect(strip.map((s) => [s.key, s.value, s.was])).toEqual([
    ["open_items", 40, 30],
    ["flow_hours", 35.5, 13],
    ["capacity_lost_hours", null, null],
    ["wasted_turns_percent", 62, 50],
  ]);
  expect(strip[1]!.detail).toBe("29 h waiting · 4.3 h held · 2 h blocked · pickup 12 min");
  expect(strip[3]!.detail).toBe("of 440 turns");
  expect(stripOf(null).map((s) => s.value)).toEqual([null, null, null, null]);
});

// EACH FIGURE FOLLOWS ITS OWN SOURCE, as the engine names it in `unread`: a figure of
// a source that was read is not called unread for another's failure.
test("a figure is unread where its own source is", () => {
  const unreadOf = (unread: string[]) =>
    stripOf({ ...snapshot([]), unread }).flatMap((s) => (s.unread ? [s.key] : []));
  expect(unreadOf([])).toEqual([]);
  expect(unreadOf(["work"])).toEqual(["open_items"]);
  expect(unreadOf(["flow"])).toEqual(["flow_hours"]);
  expect(unreadOf(["capacity"])).toEqual(["capacity_lost_hours"]);
  expect(unreadOf(["ledger"])).toEqual(["wasted_turns_percent"]);
});

// NAMES GO DOWN A LIST, DAYS GO ACROSS: a chart over seats, entries or reasons
// is a list of named bars (each split by its series where there are several),
// so every name is read in full on its own row; only a chart over days is
// drawn as columns, whose first, middle and last days are short.
test("a chart over names is drawn as named bars, and only a chart over days as columns", () => {
  const over = (kind: string, chart: "columns" | "stacked_columns" | "bars") =>
    chartShape({
      id: "c",
      title: "C",
      unit: "hours",
      kind: chart,
      x: { kind, keys: ["a"], labels: ["A"] },
      series: [{ id: "s", label: "S", values: [1] }],
      note: null,
    });
  expect(over("seat", "stacked_columns")).toBe("bars");
  expect(over("seat", "columns")).toBe("bars");
  expect(over("reason", "bars")).toBe("bars");
  expect(over("day", "stacked_columns")).toBe("columns");
  expect(over("day", "columns")).toBe("line");
});

// A LIST OF NAMED BARS IS RANKED, the most first, and each part of a row is
// said in the row's unit, as its whole is.
test("named bars are ranked the most first, each part said in its unit", () => {
  const rows = barRows({
    id: "flow_by_seat",
    title: "Where each seat's work stood",
    unit: "hours",
    kind: "stacked_columns",
    x: {
      kind: "seat",
      keys: ["cto", "riley", "pm"],
      labels: ["Agent CTO", "Riley Chen", "Agent PM"],
    },
    series: [
      { id: "held", label: "Held", values: [35, 0, 17.4] },
      { id: "stuck", label: "Stuck", values: [0, 85.8, 0.2] },
    ],
    note: null,
  });
  expect(rows.map((r) => [r.id, r.display])).toEqual([
    ["riley", "86 h"],
    ["cto", "35 h"],
    ["pm", "18 h"],
  ]);
  expect(rows[2]!.parts?.map((p) => p.display)).toEqual(["17 h", "0.2 h"]);
});

test("a stat whose key is a chart's id heads that chart, and a chart over days is drawn over time", () => {
  const view = snapshotView(
    snapshot(
      [stat("open_items", 40, "items"), stat("tokens_per_turn", 1150, "tokens")],
      [
        {
          id: "tokens_per_turn",
          title: "Tokens a turn",
          unit: "tokens",
          kind: "columns",
          x: { kind: "seat", keys: ["pm"], labels: ["Agent PM"] },
          series: [{ id: "tokens", label: "Tokens", values: [1150] }],
          note: null,
        },
        {
          id: "open_work_days",
          title: "Open work",
          unit: "items",
          kind: "columns",
          x: { kind: "day", keys: ["2026-11-19", "2026-11-20"], labels: ["Nov 19", "Nov 20"] },
          series: [{ id: "open", label: "Open", values: [30, 40] }],
          note: null,
        },
      ],
    ),
    7,
  );
  expect(view.charted.map((s) => s.key)).toEqual(["tokens_per_turn"]);
  expect(view.charts[0]!.at).toBeUndefined();
  expect(view.charts[1]!.at).toEqual([Date.parse("2026-11-19"), Date.parse("2026-11-20")]);
});

// NO CHART STANDS ALONE ON A ROW: the charts take as few rows of at most four
// as they fit, and share them as evenly as they go.
test("the charts are laid out in rows of at most four, as even as they go", () => {
  expect([1, 2, 3, 4, 5, 6, 7, 8, 9].map(chartColumns)).toEqual([1, 2, 3, 4, 3, 3, 4, 4, 3]);
});

test("a change is said in the ink of whether it is the one wanted, a share in points", () => {
  const s = { key: "k", label: "l", unit: "percent", better: "down" as const };
  expect(deltaOf({ ...s, value: 62, was: 50 })).toEqual({ value: "+12 pts", polarity: "bad" });
  expect(deltaOf({ ...s, value: 40, was: 50 })).toEqual({ value: "−10 pts", polarity: "good" });
  expect(deltaOf({ ...s, unit: "items", value: 40, was: 30 })).toEqual({
    value: "+33%",
    polarity: "bad",
  });
  expect(deltaOf({ ...s, value: 40, was: null })).toBeUndefined();
  expect(figure(1150, "tokens")).toEqual({ value: "1,150", unit: "tokens" });
  expect(figure(1, "items")).toEqual({ value: "1", unit: "item" });
});

// A FIGURE AND ITS PARTS AGREE: the tile says its hours as its detail line
// says their parts (whole from ten, else to a tenth), and a change from
// nothing says its unit.
test("a figure is whole from ten, as its parts are, and a change from nothing says its unit", () => {
  const s = { key: "k", label: "l", unit: "hours" as const, better: "down" as const };
  expect(figure(134.2, "hours")).toEqual({ value: "134", unit: "h" });
  expect(figure(4.25, "hours")).toEqual({ value: "4.3", unit: "h" });
  expect(figure(62.4, "percent")).toEqual({ value: "62%" });
  expect(deltaOf({ ...s, value: 134.2, was: 0 })).toEqual({ value: "+134 h", polarity: "bad" });
  expect(deltaOf({ ...s, unit: "minutes", value: 12, was: 0 })).toEqual({
    value: "+12 min",
    polarity: "bad",
  });
  expect(deltaOf({ ...s, unit: "percent", value: 62.44, was: 50 })).toEqual({
    value: "+12 pts",
    polarity: "bad",
  });
});

// ROUTING STAYS IN THE DASHBOARD: the engine names a page or a setting,
// never a link, and the page builds the address.
test("each press is routed by its kind, and one this page does not route is left out", () => {
  const f = finding();
  expect(actionView(action({ kind: "apply", label: "Learn on Haiku", option: 1 }), f)).toEqual({
    kind: "apply",
    label: "Learn on Haiku",
    option: 1,
  });
  expect(actionView(action({ label: "Open ENG-12", page: "item", target: "ENG-12" }), f)).toEqual({
    kind: "open",
    label: "Open ENG-12",
    href: "#/worklet/ENG-12",
  });
  // A NODE'S SETTINGS OPEN ON THE ONE THE FINDING IS ABOUT, and on the nodes where it is about
  // no one of them.
  const settings = action({
    label: "Open its settings",
    page: "node_settings",
    target: "node b",
    setting: "store.max_open_conns",
  });
  expect(actionView(settings, f)).toEqual({
    kind: "open",
    label: "Open its settings",
    href: "#/settings/nodes/node%20b/settings?q=store.max_open_conns",
  });
  expect(actionView({ ...settings, setting: null }, f)).toMatchObject({
    href: "#/settings/nodes/node%20b/settings",
  });
  expect(actionView({ ...settings, target: null }, f)).toMatchObject({ href: "#/settings/nodes" });
  expect(
    actionView(action({ label: "Add a model entry", setting: "providers.llm" }), f),
  ).toMatchObject({
    kind: "open",
    label: "Add a model entry",
  });
  expect(
    actionView(action({ kind: "step", label: "Open GitHub", url: "https://github.com/x" }), f),
  ).toEqual({
    kind: "open",
    label: "Open GitHub",
    href: "https://github.com/x",
    external: true,
  });
  expect(actionView(action({ kind: "ask", label: "Ask Crewlet", question: "Why?" }), f)).toEqual({
    kind: "ask",
    label: "Ask Crewlet",
    question: "Why?",
  });
  const fixed = (kind: string) =>
    actionView(
      action({ kind: "fix", label: "Take it" }),
      finding({ fix: { kind, sentence: "Take it.", options: [] } }),
    );
  expect(fixed("atlas_act")).toMatchObject({ kind: "open", label: "Open the atlas" });
  expect(fixed("draft_issue")).toEqual({
    kind: "open",
    label: "Take it",
    href: "#/advisor/findings/f-1",
  });
  expect(fixed("a_newer_kind")).toBeNull();
  expect(
    actionView(action({ kind: "reassign", label: "Move 6 items", items: ["A-1"], to: "x" }), f),
  ).toEqual({ kind: "reassign", label: "Move 6 items", items: ["A-1"], to: "x" });
  expect(actionView(action({ kind: "reassign", label: "Move nothing", to: "x" }), f)).toBeNull();
  expect(actionView(action({ label: "Open it", page: "nowhere", target: "x" }), f)).toBeNull();
});

test("a row is the engine's headline, one line of why, three numbers and its presses while open", () => {
  const f = finding({
    stats: [
      stat("a", 1, "turns"),
      stat("b", 2, "turns"),
      stat("c", 3, "turns"),
      stat("d", 4, "turns"),
    ],
    actions: {
      primary: action({ kind: "apply", label: "Learn on Haiku", option: 0 }),
      secondary: [
        action({ kind: "apply", label: "Learn on Mini", option: 1 }),
        action({ kind: "reassign" }),
      ],
    },
  });
  const view = findingView(f);
  // Its prefix names Agent PM, so the headline starts on what it did.
  expect(view.headline).toBe("Wasted 124 of 185 turns.");
  expect(view.why).toBe("Most of its turns moved no work.");
  expect(view.stats.map((s) => s.key)).toEqual(["a", "b", "c"]);
  expect(view.actions).toEqual({
    primary: { kind: "apply", label: "Learn on Haiku", option: 0 },
    secondary: [{ kind: "apply", label: "Learn on Mini", option: 1 }],
  });
  expect(findingView({ ...f, state: "applied" }).actions).toEqual({ primary: null, secondary: [] });
  expect(firstSentence("No full stop")).toBe("No full stop");
});

test("a primary this page does not route leaves the first press it routes leading", () => {
  const f = finding({
    actions: {
      primary: action({ label: "Open it", page: "nowhere", target: "x" }),
      secondary: [action({ label: "Open it", page: "seat", target: "dev" })],
    },
  });
  expect(findingView(f).actions).toEqual({
    primary: { kind: "open", label: "Open it", href: "#/company/org/seats/dev" },
    secondary: [],
  });
});

// ONE PRESS A ROW, ALWAYS ONE THIS PAGE CAN TAKE: a primary it does not route
// (a page this build does not know, a reassignment naming no item) gives its
// place to the first secondary it does, never leaving the row without a press.
test("a primary this page does not route gives its place to the first secondary it does", () => {
  const f = finding({
    actions: {
      primary: action({ label: "Open it", page: "nowhere", target: "x" }),
      secondary: [
        action({ kind: "reassign", label: "Move one item" }),
        action({ label: "Open the seat", page: "seat", target: "dev" }),
        action({ kind: "ask", label: "Ask Crewlet", question: "Why?" }),
      ],
    },
  });
  expect(findingView(f).actions).toEqual({
    primary: { kind: "open", label: "Open the seat", href: "#/company/org/seats/dev" },
    secondary: [{ kind: "ask", label: "Ask Crewlet", question: "Why?" }],
  });
});

/** What the Advisor's model came to when it looked into a finding, in `cause`'s words. */
const looked = (outcome: string, cause: string) => ({
  run: "run-2",
  at: "2026-11-20T03:00:00Z",
  outcome,
  cause,
  advice: "",
  read: [],
});

// A BUG THE ADVISOR'S MODEL FOUND IN CREWLET IS DRAFTED ON THE FINDING'S PAGE: from a list
// its press opens that page, and there it gives its place to the question, since a press
// that opens the page one is on does nothing. One with no words has nothing to draft.
//
// Mutations, each red: draft one for whatever a look came to; draft one from no words;
// keep the press on its own page.
test("a bug a look found is drafted on the finding's page, whose press is then the question", () => {
  const ask = action({ kind: "ask", label: "Ask Crewlet to draft it", question: "Why?" });
  const fix = { kind: "ask_crewlet", sentence: "Ask.", options: [], prompt: "Why?" };
  const drafted = (look: ReturnType<typeof looked>) =>
    findingView(
      finding({
        fix,
        look,
        actions: { primary: action({ kind: "fix", label: "Draft the issue" }), secondary: [ask] },
      }),
    );
  const bug = drafted(looked("bug", "It tries a write for ever."));
  expect(draftsIssue(bug.finding)).toBe(true);
  expect(bug.actions.primary).toEqual({
    kind: "open",
    label: "Draft the issue",
    href: "#/advisor/findings/f-1",
  });
  expect(rowActions(bug.actions).secondary.map((a) => a.label)).toEqual([
    "Draft the issue",
    "Ask Crewlet to draft it",
  ]);
  const asked = { kind: "ask", label: "Ask Crewlet to draft it", question: "Why?" };
  expect(pageActions(bug)).toEqual({ primary: asked, secondary: [] });
  for (const none of [looked("bug", ""), looked("setting", "The bucket is elsewhere.")]) {
    expect(draftsIssue(drafted(none).finding)).toBe(false);
  }
  const seat = finding({
    actions: {
      primary: action({ label: "Open the seat", page: "seat", target: "dev" }),
      secondary: [],
    },
  });
  expect(pageActions(findingView(seat)).primary?.label).toBe("Open the seat");
});

// A LIST ROW'S BUTTON ACTS: a press that only opens a page ("Open the seat")
// or Ask Crewlet leads the row's menu instead, beside the title's own link; an
// Apply, a move, an atlas fix and Take a backup stay the row's one button.
// Mutation: keep every primary a button, and the list is a column of
// buttons that only navigate.
test("a list row keeps a button only for a press that acts, and moves the rest into its menu", () => {
  const seat = action({ label: "Open the seat", page: "seat", target: "dev" });
  const apply = action({ kind: "apply", label: "Learn on haiku", option: 0 });
  const row = (primary: ReturnType<typeof action>, secondary: ReturnType<typeof action>[] = []) =>
    rowActions(findingView(finding({ actions: { primary, secondary } })).actions);
  expect(row(seat, [apply])).toEqual({
    primary: null,
    secondary: [
      { kind: "open", label: "Open the seat", href: "#/company/org/seats/dev" },
      { kind: "apply", label: "Learn on haiku", option: 0 },
    ],
  });
  expect(row(apply, [seat]).primary).toEqual({ kind: "apply", label: "Learn on haiku", option: 0 });
  expect(row(action({ label: "Take a backup", page: "backups" })).primary).toMatchObject({
    label: "Take a backup",
    acts: true,
  });
  expect(row(action({ kind: "ask", label: "Ask", question: "Why?" })).primary).toBeNull();
});

// A ROW SAYS ITS SEAT ONCE, in its prefix: a label, the why or the headline
// that opens on the seat (by its name or its handle) drops it, and a handle
// anywhere else is said by the seat's name, never as a key.
test("a row says its seat once, and never by its handle", () => {
  const subject = {
    kind: "seat",
    id: "app-engineer",
    name: "App Engineer",
    seat: "app-engineer",
    unit: "",
    schedule: "",
  };
  const f = finding({
    subject,
    source: "model",
    headline: "App Engineer used 1.4B tokens on 17 Nov.",
    why: "app-engineer ran 137 turns on 17 Nov, most on its main model. It reads its whole tree.",
    stats: [
      { ...stat("t", 1.4e9, "tokens"), label: "app-engineer tokens on 17 Nov" },
      { ...stat("n", 137, "turns"), label: "app-engineer turns on 17 Nov" },
      { ...stat("s", 40, "percent"), label: "Share of turns by app-engineer" },
      { ...stat("x", 1, "turns"), label: "app-engineer retries" },
    ],
  });
  const view = findingView(f);
  expect(view.headline).toBe("Used 1.4B tokens on 17 Nov.");
  expect(view.why).toBe("Ran 137 turns on 17 Nov, most on its main model.");
  expect(view.stats.map((s) => s.label)).toEqual([
    "Tokens on 17 Nov",
    "Turns on 17 Nov",
    "Share of turns by App Engineer",
  ]);
  expect(withoutSubject("App Engineer's turns", f)).toBe("Turns");
  expect(withoutSubject("Engineers' turns", f)).toBe("Engineers' turns");
  // NO PREFIX, NOTHING TAKEN: a row that names no subject keeps its words.
  const bare = finding({ ...f, subject: { ...subject, name: "" } });
  expect(findingView(bare).why).toBe(
    "app-engineer ran 137 turns on 17 Nov, most on its main model.",
  );
});

test("a figure links the open finding that explains it, the most costly first", () => {
  const note = finding({ id: "n", severity: "note" });
  const cost = finding({ id: "c", severity: "costs" });
  expect(explainer("wasted_turns_percent", [note, cost])?.id).toBe("c");
  expect(explainer("open_items", [note, cost])).toBeNull();
});
