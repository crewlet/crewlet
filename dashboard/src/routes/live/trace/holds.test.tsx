/**
 * Who used a seat's browser, as its turn's trace reads and draws it, over
 * records the engine's own type writes: `browser_holds.json`, which
 * `make browser-holds` regenerates and internal/events/types holds to every way
 * a hold ends and every field of its record. How it is laid out is
 * `BrowserHolds.layout.test.tsx`'s.
 */

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

import { buildPageView } from "~/app/assistant/view.ts";
import { fmtDateTime, fmtTime } from "~/lib/format.ts";
import { buildWaterfall } from "~/lib/waterfall.ts";
import { Store } from "~/protocol/index.ts";
import type { EventRecord } from "~/protocol/index.ts";
import { TestClient } from "~/test/client.tsx";
import { engineFile } from "~/test/engineFiles.ts";
import { withDerived } from "~/test/org.ts";
import { browserHolds } from "./holds.ts";
import { Waterfall, steerMarks } from "./Waterfall.tsx";

type Payload = Record<string, unknown>;

const HOLDS = engineFile<Record<string, Payload>>(
  "internal/events/types/testdata/browser_holds.json",
);

/** The job the fixture's holds are of, and the turn's next. */
const LAUNCH = String(HOLDS.handed_back!.launch_id);
const NEXT_LAUNCH = "0b1c5d77-9a3e-4a0e-bb1c-5f2e8d6a4c11";

let published = 0;
function event(type: string, at: string, payload: Payload): EventRecord {
  published += 1;
  return {
    id: `event-${published}`,
    type,
    timestamp: at,
    source: "SRE",
    actor: "SRE",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    payload: { turn_id: "turn-1", ...payload },
  };
}

/** One of the engine's records, with what a case changes of it. */
const held = (name: string, over: Payload = {}) =>
  event("agent_turn_browser_held", String(HOLDS[name]!.to), { ...HOLDS[name]!, ...over });

/** A turn of two launches, the first lost and the second still out. */
const LAUNCHES = [
  event("agent_turn_started", "2026-12-05T14:00:00Z", { started_at: "2026-12-05T14:00:00Z" }),
  event("executor_launched", "2026-12-05T14:00:20Z", { launch_id: LAUNCH, harness: "codex" }),
  event("executor_failed", "2026-12-05T14:15:00Z", {}),
  event("executor_launched", "2026-12-05T14:15:10Z", { launch_id: NEXT_LAUNCH, harness: "codex" }),
];

/** The turn's trace, with the holds its record carries. */
const draw = (...holds: EventRecord[]) => drawTurn([...LAUNCHES, ...holds]);

/** The trace of a turn whose record is `events`. */
function drawTurn(events: EventRecord[]) {
  cleanup();
  const now = Date.parse("2026-12-05T14:30:00Z");
  const store = new Store();
  store.applyOrg(
    withDerived({
      name: "Acme",
      roles: [
        { name: "Jane Founder", handle: "jane", kind: "human" },
        { name: "Sam Okafor", handle: "sam", kind: "human" },
      ],
    }) as never,
  );
  render(
    <TestClient store={store}>
      <Waterfall
        model={buildWaterfall({ events, phases: [], now, running: true, parked: true })}
        phases={[]}
        marks={steerMarks(events, "turn-1")}
        holds={browserHolds(events)}
        agent="SRE"
        selected=""
        onSelect={() => {}}
        now={now}
        turnId="turn-1"
      />
    </TestClient>,
  );
}

const section = () => screen.queryByRole("region", { name: "People who used the agent’s browser" });

/** Each hold the section draws. */
const drawn = () => [...document.querySelectorAll<HTMLElement>(".browser-hold")];

/** The lines of a hold: who and when, how it ended, and what is said of its box's report. */
const lines = (hold = drawn()[0]!) =>
  [...hold.querySelectorAll(".browser-hold-line")].map((line) => line.textContent);

/** The facts of a hold, each by its name. */
const facts = (hold = drawn()[0]!) =>
  Object.fromEntries(
    [...hold.querySelectorAll(".span-fact")].map((fact) => [
      fact.querySelector("dt")!.textContent,
      fact.querySelector("dd")!.textContent!.trim(),
    ]),
  );

/** The badges saying a person took the browser, on every lane or the one of a launch. */
const taken = (launch?: string) => [
  ...document.querySelectorAll<HTMLElement>(
    `${launch ? `[data-span="run:${launch}"] ` : ""}.browser-taken`,
  ),
];

/** What a launch's lane says of its browser, or undefined for nothing. */
const onLane = (launch: string) => taken(launch)[0]?.title;

afterEach(cleanup);

// WHO AND WHERE: each launch's lane says who took the browser in it, each
// person once, and the section draws every hold, its person by the name the
// company gives their seat, or by their handle where it holds no such seat,
// and the launch by its place among the turn's, since every lane reads
// "Launch". Each time is the reader's, its day a hover away.
//
// Mutations, each red: place every hold on the last launch; name a hold's
// person by their handle; count the launches from the last.
test("each hold is drawn on its launch, the person by name", () => {
  draw(
    held("handed_back"),
    held("handed_back_couldnt"),
    held("released"),
    held("idle", { launch_id: NEXT_LAUNCH, person: "left-since" }),
  );
  expect(onLane(LAUNCH)).toBe("Jane Founder and Sam Okafor took the agent's browser here");
  expect(onLane(NEXT_LAUNCH)).toBe("left-since took the agent's browser here");
  expect(taken()).toHaveLength(2);
  expect(drawn().map((hold) => hold.querySelector("bdi")!.textContent)).toEqual([
    "Jane Founder",
    "Sam Okafor",
    "Jane Founder",
    "left-since",
  ]);
  const { from, to } = HOLDS.handed_back as { from: string; to: string };
  expect(lines()[0]).toBe(
    `Jane Founder ${fmtTime(from)} to ${fmtTime(to)} · 4m 9s · in launch 1 of 2`,
  );
  expect(lines(drawn()[3])[0]).toMatch(/ · in launch 2 of 2$/);
  const times = [...drawn()[0]!.querySelectorAll("time")];
  expect(times.map((t) => [t.dateTime, t.title])).toEqual([
    [from, fmtDateTime(from)],
    [to, fmtDateTime(to)],
    [String(HOLDS.handed_back!.armed_at), fmtDateTime(String(HOLDS.handed_back!.armed_at))],
  ]);
});

// A TURN OF ONE LAUNCH names none: there is no other lane to tell it from.
//
// Mutation: name the launch whatever the turn's count.
test("a hold in a turn of one launch names no launch", () => {
  drawTurn([LAUNCHES[0]!, LAUNCHES[1]!, held("released")]);
  expect(lines()[0]).toMatch(/ · 2s$/);
});

// A TURN WHOSE ANSWER HOLDS ITS HOLDS AND NOTHING TIMED draws them, read or
// not: the node that stored its launch may not have answered the fleet's
// read, and "Nothing recorded yet" would say nobody took the browser.
//
// Mutation: decide the empty trace by its spans and notes alone.
test("a turn with holds and nothing timed draws them", () => {
  for (const hold of [held("released"), held("idle", { epoch: "8" })]) {
    drawTurn([hold]);
    expect(screen.queryByText("Nothing recorded yet.")).toBeNull();
    expect(section()).not.toBeNull();
  }
});

// TWO LEADERS' CLOCKS can end a hold at or a moment before its take: the
// record then says no length, never "0ms", nor the dash a time nobody knows is
// drawn as.
//
// Mutations, each red: reckon the length with no floor; say a length of nothing.
test("a hold that ends at or before its take says no length", () => {
  const { from } = HOLDS.released as { from: string };
  for (const to of ["2026-12-05T14:15:59.900Z", from]) {
    draw(held("released", { to }));
    expect(lines()[0], to).toBe(
      `Jane Founder ${fmtTime(from)} to ${fmtTime(to)} · in launch 1 of 2`,
    );
  }
});

// EVERY WAY A HOLD ENDS IS SAID, a job's end covering its wait for an answer,
// and a hand-back with what the person said they did, as theirs to say. An end
// a later build added is said as one this version cannot name, and a result of
// one as no more than the hand-back. A result on any other end is no result.
//
// Mutations, each red: say every unknown end as let go; say a result whatever
// the end.
test("each `ended_by` has words", () => {
  const said: Record<string, string> = {
    handed_back: "They handed the browser back with a note, saying they did what they took it for.",
    handed_back_couldnt:
      "They handed the browser back, saying they could not do what they took it for.",
    handed_back_untold: "They handed the browser back.",
    released: "They let go of the browser.",
    lapsed: "Control ended: it timed out.",
    idle: "Control ended: they stopped using the browser.",
    job_ended: "Control ended: the agent's job ended, or paused to wait for an answer.",
    revoked: "Control ended: they were no longer allowed to control this browser.",
  };
  expect(Object.keys(HOLDS).sort()).toEqual(Object.keys(said).sort());
  for (const [name, words] of Object.entries(said)) {
    draw(held(name));
    expect(lines()[1], name).toBe(words);
  }
  draw(held("released", { ended_by: "taken_over" }));
  expect(lines()[1]).toBe("This version of the dashboard cannot say how it ended.");
  draw(held("handed_back", { result: "in_part" }));
  expect(lines()[1]).toBe("They handed the browser back with a note.");
  draw(held("released", { result: "done" }));
  expect(lines()[1]).toBe("They let go of the browser.");
});

// WORDS ARE NEVER MARKUP NOR A LINK: the note is quoted whole, its own lines
// kept; a site is its host and port, nothing past them whatever the box sent;
// a tab's title stands apart from its site, so one spelling an address is not
// read as one; and each is isolated, so its direction turns nothing around it.
//
// Mutations, each red: draw a site as the origin sent; draw a title and its
// site in one run; drop a title's isolation.
test("the note is the person's words and the origins are plain text", () => {
  const note = "Use <b>Billing</b>, then\nhttps://vendor.example/pay";
  draw(
    held("handed_back", {
      note,
      origins: [
        "https://vendor.example",
        "http://vendor.example",
        "https://jane:pass@login.vendor.example:8443/in?code=1",
        "https://bücher.example",
        "about:",
        "chrome-error:",
        "",
      ],
      tabs_opened: [{ id: "t1", title: "https://bank.example/login", origin: "https://a.example" }],
      tabs_closed: [],
      tabs_more: 0,
    }),
  );
  const hold = drawn()[0]!;
  expect(hold.querySelector("blockquote")!.textContent).toBe(note);
  expect(hold.querySelector("a, b")).toBeNull();
  expect([...hold.querySelectorAll(".browser-hold-site bdi")].map((s) => s.textContent)).toEqual([
    "vendor.example",
    "login.vendor.example:8443",
    "xn--bcher-kva.example",
    "a blank page",
    "a page of the browser's own",
    "an address the dashboard cannot read",
  ]);
  expect([...hold.querySelectorAll(".browser-tab bdi")].map((s) => s.textContent)).toEqual([
    "https://bank.example/login",
    "a.example",
  ]);
  draw(held("released"));
  expect(drawn()[0]!.querySelector("blockquote")).toBeNull();
  draw(held("handed_back", { note: " \n\t " }));
  expect([drawn()[0]!.querySelector("blockquote"), lines()[1]]).toEqual([
    null,
    "They handed the browser back, saying they did what they took it for.",
  ]);
});

// WHETHER THE AGENT WAS HELD OFF is said as its box told Crewlet, at the time
// the node tracing the hold first heard it, which is not when the hold began:
// a node the seat moved from may have heard it earlier. With no word that it
// was, what the box did say is: the calls it refused, which it refuses before
// it has the agent held off, and that the agent stayed connected. Neither fact
// is said for the other.
//
// Mutations, each red: say the agent held off from the time heard; say an
// agent not heard held off as held off; drop what was not heard of the
// connection; drop the refused calls; drop the connection heard of.
test("whether the agent was held off is said as its box told Crewlet", () => {
  const heldOff = `Held off the browser, as its box told Crewlet at ${fmtTime(HOLDS.lapsed!.armed_at as string)}`;
  const notTold = "Its box did not tell Crewlet that it was held off the browser";
  const said: [string, Payload, string][] = [
    ["lapsed", { agent_held_off: true }, heldOff],
    ["lapsed", {}, `${heldOff}, but not that it stayed connected to it`],
    ["released", {}, `${notTold}, only that it stayed connected to it`],
    [
      "released",
      { model_refused: 2 },
      `${notTold}, only that its new calls were refused and that it stayed connected to it`,
    ],
    [
      "released",
      { agent_held_off: false, model_refused: 2 },
      `${notTold}, only that its new calls were refused`,
    ],
    ["released", { agent_held_off: false }, notTold],
    ["job_ended", { model_refused: 2 }, notTold],
  ];
  for (const [name, over, words] of said) {
    draw(held(name, over));
    expect(facts().Agent, words).toBe(words);
  }
});

// EVERY WORD OF THE BOX'S IS SAID TO BE ITS OWN, in the entry it is of: a
// hold a park or the job's end cut, whose report never came, still has what
// its box told Crewlet of the agent, and that line says whose word it is.
//
// Mutations, each red: drop the line over the report; say the box's measure
// of the input as Crewlet's own.
test("what the box said of a hold is said to be its own, in the hold's entry", () => {
  const usual = { armed_at: "2026-12-05T14:25:02Z", agent_held_off: true };
  draw(held("handed_back"), held("job_ended", usual));
  const [reported, cut] = drawn();
  expect(lines(reported).at(-1)).toBe("Its box reported:");
  expect(reported!.querySelectorAll(".span-facts")[1]!.previousElementSibling!.textContent).toBe(
    "Its box reported:",
  );
  expect(facts(reported)["Input shown"]).toContain("In the box, by its own account: half within");
  expect(facts(cut)).toEqual({
    Agent: `Held off the browser, as its box told Crewlet at ${fmtTime(usual.armed_at)}`,
    "Input shown": "Not measured",
  });
  expect(lines(cut).at(-1)).toBe(
    "No report came from its box, so the sites, the tabs and any calls it refused are not known.",
  );
});

// THE CALLS ITS BOX TURNED AWAY, each count as it is; and with none, nothing,
// since "none refused" would read as calls that went through.
//
// Mutation: say none refused where the box refused and stopped none.
test("the agent's calls the box refused or stopped are counted, and none is not said", () => {
  for (const [over, words] of [
    [{}, "2 refused, and one already running was stopped"],
    [{ cut: false }, "2 refused"],
    [{ model_refused: 0 }, "One already running was stopped"],
    [{ model_refused: 0, cut: false }, undefined],
  ] as const) {
    draw(held("handed_back", over));
    expect(facts()["Agent's calls"]).toBe(words);
  }
});

// A BOX THAT REPORTED NOTHING LEAVES THE SITES, THE TABS AND THE CALLS UNKNOWN,
// which is not none of them, whatever the record's zeros read as.
//
// Mutation: read a record with no report as one whose report is all zeros.
test("a hold with no report says so, and nothing a report would say", () => {
  draw(held("job_ended", { model_refused: 4, cut: true, origins: ["https://vendor.example"] }));
  expect(facts()).toEqual({
    Agent: "Its box did not tell Crewlet that it was held off the browser",
    "Input shown": "Not measured",
  });
  expect(lines().at(-1)).toBe(
    "No report came from its box, so the sites, the tabs and any calls it refused are not known.",
  );
  expect(section()!.textContent).not.toContain("vendor");
});

// A REPORT PAST ITS BOUND DROPS THE TABS IT NAMES INTO A COUNT, so an empty
// list beside one is not "none", and the count is of openings and closings: a
// tab both opened and closed is two. Where it names none, the count is the
// only one, never "more" or "other".
//
// Mutations, each red: say none opened or closed wherever both lists are
// empty; say a count with no tab named as more of them.
test("no tab is said to have opened or closed only where the report left none out", () => {
  draw(held("handed_back_untold"));
  expect(facts()).toMatchObject({ "Sites loaded": "None", Tabs: "None opened or closed" });
  draw(held("idle"));
  expect(facts()).not.toHaveProperty("Other tabs");
  expect(facts().Tabs).toBe("Opened or closed 21 times, none named in the report");
  draw(held("handed_back"));
  expect(facts()).toMatchObject({
    "Tabs opened": "Sign inlogin.vendor.example:8443(no title)a blank page",
    "Tabs closed": "Signed inlogin.vendor.example:8443",
    "Other tabs": "Opened or closed 3 more times",
  });
});

// HOW FAST THEIR INPUT SHOWED is two measures on two clocks, each said alone;
// and one missing, or of a shape a later build sends, was not measured.
//
// Mutation: draw the figures of a measure whose shape this build does not know.
test("a latency shape this build does not know reads Not measured", () => {
  draw(held("handed_back"));
  expect(facts()["Input shown"]).toBe(
    "On their screen: half within 120ms, 95% within 180ms (41 samples)" +
      "In the box, by its own account: half within 90ms, 95% within 90ms (1 sample)",
  );
  draw(held("handed_back_couldnt"));
  expect(facts()["Input shown"]).toBe(
    "On their screen: not measured" +
      "In the box, by its own account: half within 98ms, 95% within 142ms (12 samples)",
  );
  for (const latency of [
    null,
    undefined,
    "fast",
    [120, 180],
    { key_to_paint: null, box: null },
    { key_to_paint: { samples: 41, p50_us: 120_000, p95_us: 180_000 }, box: 90 },
    { key_to_paint: { samples: 0, p50_ms: 0, p95_ms: 0 }, box: null },
    { key_to_paint: { samples: 2, p50_ms: -1, p95_ms: 180 }, box: null },
    { key_to_paint: { samples: 2, p50_ms: "120", p95_ms: "180" }, box: null },
    { key_to_paint: { samples: 2, p50_ms: 120, p95_ms: "180" }, box: null },
    { key_to_paint: { samples: 2, p50_ms: 120, p95_ms: -1 }, box: null },
  ]) {
    draw(held("handed_back", { latency }));
    expect(facts()["Input shown"], JSON.stringify(latency)).toBe("Not measured");
  }
});

// A RECORD THIS BUILD CANNOT READ IS LEFT OUT WHOLE, its lane's badge with it,
// and counted: a turn whose only record it is says so, never what a turn whose
// browser nobody took says.
//
// Mutations, each red: drop a check of holds.ts, and the record is drawn;
// count only the records read.
test("a record this build cannot read is left out whole, and counted", () => {
  const tab = { id: "t1", title: "Sign in", origin: "https://vendor.example" };
  const unreadable: Record<string, unknown[]> = {
    launch_id: [undefined, null, "", 7],
    epoch: [undefined, null, 0, -1, 1.5, "3"],
    person: [undefined, null, " ", 7, { handle: "jane" }],
    from: [undefined, null, "", "0001-01-01T00:00:00Z", "yesterday", 1_764_943_503],
    to: [undefined, null, "", "0001-01-01T00:00:00Z", "yesterday", 1_764_943_503],
    ended_by: [undefined, null, "", 3],
    result: [null, true, { said: "done" }],
    note: [null, 7, ["a", "b"]],
    armed_at: [null, "", "0001-01-01T00:00:00Z", "soon", 5],
    agent_held_off: [undefined, null, "true", 1],
    box_report: [undefined, null, "true", 1, {}],
    model_refused: [undefined, null, -1, 0.5, "2"],
    cut: [undefined, null, "false", 0],
    origins: [undefined, null, "https://vendor.example", [null], [7]],
    tabs_opened: [undefined, null, {}, [null], [{ ...tab, title: 7 }], [{ ...tab, origin: null }]],
    tabs_closed: [undefined, null, {}, [null], [{ ...tab, title: 7 }], [{ ...tab, origin: null }]],
    tabs_more: [undefined, null, -1, 0.5, "3"],
  };
  for (const [field, values] of Object.entries(unreadable)) {
    for (const value of values) {
      const read = browserHolds([held("handed_back", { [field]: value })]);
      expect(read, `${field}: ${JSON.stringify(value)}`).toEqual({ read: [], unread: 1 });
    }
  }
  draw(held("handed_back", { epoch: 0 }), held("released"), held("idle", { epoch: "8" }));
  expect(drawn().map((hold) => lines(hold)[1])).toEqual(["They let go of the browser."]);
  expect(section()!.lastElementChild!.textContent).toBe(
    "This version of the dashboard cannot read 2 more records of a person using the agent's browser: reload the page.",
  );
  draw(held("handed_back", { epoch: 0 }));
  expect([drawn(), onLane(LAUNCH)]).toEqual([[], undefined]);
  expect(section()!.textContent).toBe(
    "People who used the agent’s browser" +
      "This version of the dashboard cannot read 1 record of a person using the agent's browser: reload the page.",
  );
  draw();
  expect(section()).toBeNull();
});

// A LONG LIST IS A GLANCE UNTIL ASKED: its first rows, and how many are held
// back, every one a press away. One row more is drawn, never folded behind a
// button the size of it.
//
// Mutations, each red: draw every row at once; fold one row.
test("a long list of sites or tabs shows its first until a reader asks for the rest", () => {
  const origins = Array.from({ length: 12 }, (_, i) => `https://site-${i}.example`);
  const tabs = origins.map((origin, i) => ({ id: `t${i}`, title: `Tab ${i}`, origin }));
  draw(held("handed_back", { origins, tabs_opened: tabs, tabs_closed: [] }));
  const shown = () => [
    document.querySelectorAll(".browser-hold-site").length,
    document.querySelectorAll(".browser-tab").length,
  ];
  expect(shown()).toEqual([8, 4]);
  fireEvent.click(screen.getByRole("button", { name: "Show 4 more" }));
  fireEvent.click(screen.getByRole("button", { name: "Show 8 more" }));
  expect(shown()).toEqual([12, 12]);
  const few = { origins: origins.slice(0, 9), tabs_opened: tabs.slice(0, 5), tabs_closed: [] };
  draw(held("handed_back", few));
  expect([shown(), screen.queryByRole("button", { name: /^Show/ })]).toEqual([[9, 5], null]);
});

// A SITE, A TITLE OR A NOTE CAN CARRY WHAT A PERSON READ OR TYPED THERE, so the
// section is no part of the outline every Ask Crewlet question carries. The
// lane's badge is, saying only that the browser was taken: its tooltip, which
// names who took it, is not.
//
// Mutation: drop the attribute from the section, and the outline names it.
test("the section is private", () => {
  draw(held("handed_back"), held("idle", { epoch: "8" }));
  const outline = JSON.stringify(buildPageView(document.body));
  expect(outline).toContain("browser taken");
  for (const word of ["People who used", "vendor", "Sign", "Billing", "Jane", "cannot read"])
    expect(outline, word).not.toContain(word);
});

// THE SECTION FOLLOWS THE NOTES, which say what a person told the agent before
// this says what a person did in its browser.
//
// Mutation: draw the section before the notes.
test("the section follows the notes", () => {
  draw(
    event("agent_turn_steered", "2026-12-05T14:04:00Z", {
      note_id: "n1",
      outcome: "expired",
      note: "The vendor moved billing.",
    }),
    held("handed_back"),
  );
  const notes = screen.getByRole("region", { name: "Notes sent to this turn" });
  expect(notes.compareDocumentPosition(section()!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
});
