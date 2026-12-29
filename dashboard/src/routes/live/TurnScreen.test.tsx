/**
 * The Turn screen as a screen, rather than as three pure functions.
 *
 * Its helpers had tests and its rendering did not, which is exactly backwards
 * for a page whose failures are all claims: this screen states how long a turn
 * took, how it ended and whether anything went wrong, and every one of those
 * is a sentence beside a number rather than a number alone. A caption that
 * says the wrong thing about a right number is the defect this page keeps
 * having, and no test over `turnSpan` or `outcomeOf` can see one.
 *
 * Each case below is a claim the page was making, or refusing to make, that
 * the rows it holds do not support, but one: it holds the suite's own frame
 * runner, `framesRun`, to giving up on a page that never stops asking.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect, useState } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { TURN_TABS, TurnPeek, TurnScreen } from "./Turn.tsx";
import { WATCH_TAB, watchHref } from "~/lib/turns.ts";
import { ABSORBED } from "~/contract/turnbands.ts";
import { RECORDED_EVENT_TYPE } from "~/contract/wire.ts";
import { Router } from "~/app/router.tsx";
import { HOLD_FRAMES } from "~/lib/scroller.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
import type { EventRecord, TurnAnswer } from "~/protocol/index.ts";
import { engineFile } from "~/test/engineFiles.ts";
import { ZERO_VERSIONS } from "~/test/liveCall.ts";
import { afterMicrotasks, settled } from "~/test/settle.ts";
import {
  drawnRef,
  expectNamedLinks,
  namedAnswer,
  NAMED_LINE,
  NAMED_REFS,
} from "~/test/namedRefs.tsx";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
});

afterEach(() => {
  cleanup();
  sessionStorage.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const TURN = "t-77";

function event(over: Partial<EventRecord> & { type: string }): EventRecord {
  return {
    id: over.type + "-" + (over.timestamp ?? ""),
    source: "engine",
    actor: "CEO",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    timestamp: "2026-09-13T10:00:00Z",
    ...over,
  } as EventRecord;
}

/** A finished execute phase that took `durationMs`, as the engine publishes it. */
function phase(at: string, durationMs: number, over: Record<string, unknown> = {}): EventRecord {
  return event({
    type: "agent_phase_completed",
    timestamp: at,
    payload: {
      turn_id: TURN,
      phase: "execute",
      iteration: 1,
      role: "CEO",
      model: "claude-sonnet-5",
      total_tokens: 1200,
      rounds_used: 2,
      duration_ms: durationMs,
      ...over,
    },
  });
}

/**
 * One `prompt.size` measurement for this turn's executor, at iteration 1.
 *
 * Each call gets its own instant, because a re-run turn publishes several of
 * these under ONE phase key and two events sharing an id is a shape the store
 * never produces.
 */
let measured = 0;
function promptSize(payload: Record<string, unknown>): EventRecord {
  measured++;
  return event({
    type: "prompt.size",
    timestamp: `2026-09-13T10:00:${String(measured).padStart(2, "0")}Z`,
    payload: { turn_id: TURN, phase: "execute", iteration: 1, ...payload },
  });
}

/** Stand on one of the screen's tabs, as a reader's URL does. */
function onTab(tab: "timeline" | "transcript" | "context" | "tools") {
  location.hash = `#/live/turns/${TURN}${tab === "timeline" ? "" : `?tab=${tab}`}`;
}

beforeEach(() => onTab("transcript"));

/**
 * Mount the screen over one stubbed answer, on one of its tabs.
 *
 * THE TAB IS THE URL'S, as a reader's is: the phase cards are the Transcript
 * tab's, the brief and the prompt weights the Context tab's, and the header,
 * the page bar and what went wrong are on every tab.
 */
function mount(
  answer: Partial<TurnAnswer>,
  tab: "timeline" | "transcript" | "context" | "tools" = "transcript",
) {
  onTab(tab);
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({ turn_id: TURN, events: [], truncated: false, nodes: [], ...answer })
      : Promise.resolve({});
  return frame(store, socket);
}

/** Open the page bar's menu: other attempts, traces, and the turn as JSON. */
async function openWaysOut() {
  fireEvent.click(await screen.findByRole("button", { name: /More on this turn/ }));
}

/** The screen inside what the frame mounts around every screen. */
function frame(store: Store, socket: LiveSocket) {
  return render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <TurnScreen turnId={TURN} />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
}

// WHAT WOKE A TURN NAMES WHAT IT IS ABOUT (the trigger's refs), and the page
// draws each as a marked link to its page the reader may open, and what they
// may not, or what is gone, as its marked words.
test("what woke a turn links what it names", async () => {
  onTab("context");
  const store = new Store();
  const socket = new LiveSocket(store);
  const trigger = {
    id: "ev-1",
    type: "work_pickup",
    summary: `SRE was ${NAMED_LINE}`,
    refs: NAMED_REFS,
  };
  (
    socket as unknown as { query: (what: string, p: Record<string, unknown>) => Promise<unknown> }
  ).query = (what, p) =>
    what === "turn"
      ? Promise.resolve({
          turn_id: TURN,
          events: [phase("2026-09-13T10:01:30Z", 90_000, { trigger })],
          truncated: false,
          nodes: [],
        })
      : what === "references"
        ? Promise.resolve(namedAnswer(p))
        : Promise.resolve({});
  frame(store, socket);
  await waitFor(() => expect(drawnRef(document.body, "ENG-287").tagName).toBe("A"));
  expectNamedLinks(document.body);
});

// THE DURATION THE ENGINE MEASURED REACHES THE CARD.
//
// It used to be reconstructed by pairing the completed record with the
// `agent_phase_started` that shares its key — and on this screen's own reason
// for existing, a turn deep-linked while it runs, neither half of that pairing
// is in the browser. Asserted through the render because the plumbing is four
// hops long (payload → fromPhaseEvent → phaseDuration → PhaseCard) and each
// hop was capable of dropping it silently.
test("a phase card shows the duration off the record itself", async () => {
  mount({ events: [phase("2026-09-13T10:01:30Z", 90_000)] });
  expect(await screen.findByTitle("how long this phase took")).toHaveProperty(
    "textContent",
    "1m 30s",
  );
});

// THE TABS STAND ONE STEP ABOVE WHAT THEY SWITCH: the header that carries
// them and the body under it share one `.tab-detail` column, spaced by the
// shared tab step, while the body keeps the page's own step between its
// parts. Mutation: put the body back as the page's sibling and this fails.
test("the turn's tabs and its body stand in one tab column", async () => {
  mount({ events: [phase("2026-09-13T10:01:30Z", 90_000)] });
  await screen.findByTitle("how long this phase took");
  const head = document.querySelector(".trace-head")!;
  expect(head.parentElement?.classList.contains("tab-detail")).toBe(true);
  expect(head.parentElement?.querySelector(":scope .trace-body .trace-panel")).toBeTruthy();
});

// A CUT VIEW NAMES THE GAP, IN THE HEADER AND ABOVE THE PANELS.
//
// `EventLog.Turn` orders oldest first and stops at the store's per-turn cap,
// so a head-only read lost the turn's ENDING — the two records this header
// reads its outcome, its wall clock and its plan summary off — and a cut turn
// was indistinguishable from one that never finished. The answer recovers the
// ending beside the opening now, so what is missing is the MIDDLE, and the
// page says that rather than warning it cannot answer its own question.
test("a cut view names the middle as the gap, not the ending", async () => {
  mount({ events: [phase("2026-09-13T10:01:30Z", 90_000)], truncated: true });
  expect(await screen.findByText(/middle not shown/)).toBeTruthy();
  expect(
    screen.getByText(/Too long to show in full; the middle phases are missing\./),
  ).toBeTruthy();
  // Neither note may state what it used to: "no turn record" is a claim about
  // the TURN, and "first to last event" is a claim about
  // a window this page can no longer assume is whole. Both are `Fact.note`
  // now rather than a tile's caption, and the assertion is unchanged by that
  // on purpose — what must not appear is the sentence, wherever it is drawn.
  expect(screen.queryByText("no turn record")).toBeNull();
  expect(screen.queryByText("first to last event")).toBeNull();
});

// AND THE RECOVERED ENDING IS READ, so a cut turn reports how it ended.
//
// This is the whole reason the answer does a second seek: the outcome is the
// headline of this page, and a head-only read put an em dash where it goes on
// exactly the long turns worth opening.
test("a cut view still reports the outcome, off the recovered record", async () => {
  mount({
    truncated: true,
    events: [
      phase("2026-09-13T10:01:30Z", 90_000),
      event({
        type: "turn_completed",
        timestamp: "2026-09-13T10:40:00Z",
        payload: { turn_id: TURN, review_outcome: "done", outcome: "delivered" },
      }),
    ],
  });
  // BOTH FRAMES REPORT IT, because both render `turnFacts`: the word is the
  // fact's value and WHOSE word it is — the reviewer's verdict or the
  // executor's own — is its note. This case is about the note: a cut view
  // recovers the turn's ending from the record rather than from the rows it
  // holds, and `delivered the work` is that recovery being read. It used to
  // reach only the page, through a tile the rail had no room for.
  expect((await screen.findAllByText("done")).length).toBeGreaterThan(0);
  expect(screen.getByTitle("delivered the work")).toBeTruthy();
});

// AND IT DOES NOT CLAIM THE TURN WAS CLEAN. "Nothing went wrong" is a claim
// over every row of the turn, and a cut view has rows it never saw — any of
// which could be the guard breach that ended it.
test("a cut view withholds the clean badge, and a complete one gives it", async () => {
  const complete = [
    phase("2026-09-13T10:01:30Z", 90_000),
    event({
      type: "agent_turn_completed",
      timestamp: "2026-09-13T10:01:31Z",
      payload: { turn_id: TURN, failed: false, decision: "done" },
    }),
  ];
  // THE CONTROL FIRST, or the absence below passes on a page that never
  // renders the badge at all.
  mount({ events: complete });
  expect(await screen.findByText("nothing went wrong")).toBeTruthy();

  cleanup();
  mount({ events: complete, truncated: true });
  await screen.findByText(/middle not shown/);
  expect(screen.queryByText("nothing went wrong")).toBeNull();
});

// A FIRE'S CONVERSATION IS ITS SCHEDULE'S, AND THE PAGE SAYS SO. A schedule's
// fire carries its schedule's key as the turn's conversation — `schedule/`, the
// scope, the scope's id and the name, each escaped — which no surface holds and
// nobody replies into: the page prints it as every row prints a key, decoded,
// says the turn was a fire of that schedule and keeps the key as sent on its
// title. Any other turn's key is still the external conversation it served.
//
// Mutation: print the key as sent, or caption a schedule's key as the external
// conversation the turn served, and this fails.
test("a fire's conversation is printed as its schedule, decoded", async () => {
  const served = (key: string) => [
    phase("2026-09-13T10:01:30Z", 90_000),
    event({
      type: "agent_turn_completed",
      timestamp: "2026-09-13T10:01:31Z",
      payload: { turn_id: TURN, failed: false, decision: "done", conversation_key: key },
    }),
  ];
  const fire = "schedule/unit/eng/weekly%20report";
  mount({ events: served(fire) });
  expect(await screen.findByText("schedule/unit/eng/weekly report")).toBeTruthy();
  expect(screen.getByText("the schedule this turn was a fire of")).toBeTruthy();
  expect(screen.getAllByTitle(fire).length).toBeGreaterThan(0);
  expect(screen.queryByText("the external conversation this turn served")).toBeNull();

  cleanup();
  mount({ events: served("slack:C9:1718.001") });
  expect(await screen.findByText("the external conversation this turn served")).toBeTruthy();
});

// prompt.size REACHES THE PAGE, EVERY TERM OF IT.
//
// A whole row of integers per phase was banded into `given` and read by
// nobody: the screen took `prefetch_summary` out of that band and dropped the
// rest, so the only route to a phase's prompt size was the raw payload of a
// row in the residual list. The tool-definition array is the term the ENGINE
// then turned out not to be measuring either — the largest one — so a column
// that renders a permanent 0 is the failure this case exists to catch, which
// is why the figures asserted are ones only a measuring engine produces.
test("each phase's prompt size is rendered rather than banded and dropped", async () => {
  mount(
    {
      events: [
        phase("2026-09-13T10:01:30Z", 90_000),
        promptSize({
          approximate_tokens: 7400,
          system_bytes: 24000,
          user_bytes: 1200,
          tool_bytes: 3800,
          tool_count: 11,
        }),
      ],
    },
    "context",
  );
  expect(await screen.findByText("Prompt sent")).toBeTruthy();
  expect(screen.getByTitle("the engine's own approximation").textContent).toBe("7,400");
  expect(screen.getByTitle("bytes in the system prompt")).toBeTruthy();
  // THE TOOL ARRAY IS ON THE PAGE, which is the term this panel was blind to
  // and the dominant one: a measured turn read ~6,900 tokens here against the
  // provider's 205,000.
  expect(screen.getByTitle("11 tool definitions, as compact JSON").textContent).toBe("3.7 KiB");
});

// TWO MEASUREMENTS ARE TWO ROWS, NEVER ONE MERGED ROW.
//
// The panel used to collapse a repeated `phase|iteration` into one row with an
// `×N` chip, reading a repeat as the turn's dispatch having been re-delivered.
// A redelivery mints a new run id (`adr/0017`) and the turn query is
// `WHERE turn_id = ?`, so the attempts never share a page: two measurements
// here are two prompts this turn sent. Merged into one, the row reported one
// prompt's figures over the other's and called two prompts a token range.
test("two measurements under one phase key draw two rows, not one merged row", async () => {
  mount(
    {
      events: [
        phase("2026-09-13T10:01:30Z", 90_000),
        promptSize({ approximate_tokens: 1753, system_bytes: 24000, user_bytes: 2800 }),
        promptSize({ approximate_tokens: 1814, system_bytes: 900, user_bytes: 0 }),
      ],
    },
    "context",
  );
  await screen.findByText("Prompt sent");
  const tokens = screen.getAllByTitle("the engine's own approximation");
  expect(tokens.map((t) => t.textContent)).toEqual(["1,753", "1,814"]);
  // EACH ROW KEEPS ITS OWN FIGURES: merged, the second's replaced the first's.
  const systems = screen.getAllByTitle("bytes in the system prompt");
  expect(systems.map((s) => s.textContent)).toEqual(["23 KiB", "900 B"]);
});

// EVERY FIGURE COLUMN SHARES ONE BOX WITH THE ROWS AROUND IT.
//
// `.num-col` is a fixed width and `.num-block` scrolls sideways when the port
// is narrower than the table. What makes the two work together is that all the
// rows are sized as ONE box (`.num-rows`): sized per row instead, each row's
// width is its own tag and its own chips, so the moment the block is clamped
// every row falls back to a different width and the columns splay — a phone
// drew 12 KB, 23 KB and 5.3 KB at three x positions under one heading.
//
// ASSERTED AS ANCESTRY, because jsdom computes no layout: the splay has no DOM
// signature, but the structure that prevents it does, and a figure column
// added outside the shared box is exactly how it comes back.
test("every figure column sits inside the box the rows are sized as", async () => {
  mount(
    {
      events: [
        phase("2026-09-13T10:01:30Z", 90_000),
        event({
          type: "prefetch_summary",
          timestamp: "2026-09-13T10:00:00Z",
          payload: { turn_id: TURN, open_asks_hit: true, open_asks_bytes: 1016 },
        }),
        promptSize({ approximate_tokens: 7400, system_bytes: 24_000, user_bytes: 1200 }),
      ],
    },
    "context",
  );
  // BOTH TABLES, asserted by their own headings first: the prefetch half's
  // single figure is a column too — it was a bare trailing span — and without
  // this the loop below passes on a page that renders only the other half.
  await screen.findByText("Prompt sent");
  await screen.findByText("Reached the prompt");
  const columns = document.querySelectorAll(".num-col");
  expect([...columns].map((c) => c.textContent)).toContain("1016 B");
  for (const col of columns) {
    expect(col.closest(".num-rows"), col.textContent ?? "").toBeTruthy();
    expect(col.closest(".num-block"), col.textContent ?? "").toBeTruthy();
  }
});

// A LEDGER CELL THAT CAN BE CUT SAYS ITS WHOLE TEXT SOMEWHERE.
//
// `.truncate` cuts at a PIXEL, and until `.num-rows .truncate` was given a
// measure it never fired in these rows at all: inside a `max-content` box every
// item is drawn at its full width, so the class was decoration and the BLOCK
// grew in its place — which is how one 455px note came to push a figure column
// off a 1570px screen. The block holds its columns now and the prose is what
// gives, so the title is the only remaining copy of the rest of the sentence.
//
// THE THREAD NOTE IS THE ONE THAT REACHES IT: 455px against a 320px measure,
// and it grows with the message count's digits, where the other three the
// blocks can say all arrive whole under 250px.
//
// jsdom computes no layout, so the CUT cannot be asserted here. The `title`
// can, and it is exactly what goes missing when the next truncating cell is
// added beside these two.
test("a ledger cell that can be cut carries its whole text in a title", async () => {
  mount(
    {
      events: [
        event({
          type: "prefetch_summary",
          timestamp: "2026-09-13T10:00:00Z",
          payload: {
            turn_id: TURN,
            thread_context_hit: true,
            thread_context_bytes: 4096,
            thread_context_read: true,
            thread_context_posts: 12,
            thread_context_stopped_short: true,
          },
        }),
      ],
    },
    "context",
  );
  const note = await screen.findByText(/not the newest\. The thread was too long\./);
  expect(note.className).toContain("truncate");
  expect(note.getAttribute("title")).toBe(note.textContent);
  const label = screen.getByText("The thread so far");
  expect(label.className).toContain("truncate");
  expect(label.getAttribute("title")).toBe("The thread so far");
});

// A TURN THAT ANSWERED WITH NOTHING IS AN EMPTY STATE, not a blank page — and
// the empty state must not fire on a turn whose phases are arriving on the
// stream instead, which is the deep-link-while-running case.
test("a turn with no events at all says so", async () => {
  mount({ events: [] });
  expect(await screen.findByText("No events for this turn")).toBeTruthy();
});

// …AND DOES NOT FIRE WHEN THE PHASES ARE ARRIVING ON THE STREAM.
//
// The other half of the same condition, and the half the case above cannot
// see: the empty state is guarded on the store's rows as well as the query's,
// so a turn deep-linked WHILE IT RUNS — the one this screen exists for — must
// show the phase it is on rather than "no events for this turn". Without this
// case, deleting the store term from the guard leaves the whole route suite
// green.
test("a running turn's streamed phases keep the empty state away", async () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  // The QUERY comes back empty — the store's write has not reached the event
  // log yet, which is exactly the deep-link-while-running race.
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({ turn_id: TURN, events: [], truncated: false, nodes: [] })
      : Promise.resolve({});
  // `failed` is optional on a query row and required on a streamed envelope;
  // this phase did not fail.
  store.applyEvent({ ...phase("2026-09-13T10:01:30Z", 90_000), failed: false });

  frame(store, socket);

  expect(await screen.findByTitle("how long this phase took")).toBeTruthy();
  expect(screen.queryByText("No events for this turn")).toBeNull();
});

// THE TRACE BUTTONS NAME THIS TURN'S TRACES, AND NOBODY ELSE'S.
//
// `usePhaseEvents` is the store's GLOBAL phase slice — every seat's completed
// phase, every turn's, two hundred deep — and the header folded it whole, so a
// tab left open on a busy company offered "Trace 2 of 4" buttons leading into
// other turns. This case is the worst shape of it: the deep-link-while-running
// turn, where the query answers with nothing at all and the ONE trace button
// therefore came entirely from whichever foreign phase landed most recently.
test("the trace buttons name this turn's traces, not the tab's", async () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({ turn_id: TURN, events: [], truncated: false, nodes: [] })
      : Promise.resolve({});
  // Another seat's turn, landing in the same tab a moment before this one's.
  store.applyEvent({
    ...phase("2026-09-13T10:00:00Z", 1_000, { turn_id: "t-elsewhere", role: "CFO" }),
    failed: false,
    trace_id: "trace-elsewhere",
  });
  store.applyEvent({
    ...phase("2026-09-13T10:01:30Z", 90_000),
    failed: false,
    trace_id: "trace-mine",
  });

  frame(store, socket);

  // ONE trace, not two: the plural form is what a reader is offered when a
  // turn was genuinely resumed elsewhere, and this turn was not.
  await openWaysOut();
  const item = await screen.findByRole("menuitem", { name: /^Trace/ });
  expect(screen.queryByText(/Trace 1 of/)).toBeNull();
  fireEvent.click(item);
  expect(location.hash).toContain("trace-mine");
  expect(location.hash).not.toContain("trace-elsewhere");
});

// THE DOWNLOADED FILE SAYS WHAT THE SCREEN SAYS.
//
// The page marks a capped turn with a badge and a banner because its opening
// and ending without its middle is indistinguishable from a turn that died
// early. The export carried the same rows with no such marker, so a reader who
// attached `turn-<id>.json` to a bug report handed on the exact ambiguity this
// read exists to remove — and whoever opened it could not tell an incomplete
// turn from a complete one.
test("the exported turn carries the truncation flag", async () => {
  mount({ events: [phase("2026-09-13T10:01:30Z", 90_000)], truncated: true });

  let written = "";
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: (t: string) => ((written = t), Promise.resolve()) },
  });
  await openWaysOut();
  fireEvent.click(await screen.findByRole("menuitem", { name: /Copy turn as JSON/ }));

  await waitFor(() => expect(written).not.toBe(""));
  expect(JSON.parse(written)).toHaveProperty("truncated", true);
});

// THE STORE'S OWN TRACE LIST IS NOT A DERIVATION, and the page prefers it.
//
// A list folded from the rows this page holds can only name the traces of rows
// it HOLDS: a cut view is missing its middle and a turn past the retention
// window is missing most of itself, so a trace that lived only in the gap is
// one the fold can never reach. `internal/api/queries/insight.go` seeks them
// separately for exactly that reason.
test("a trace the rows never carried still reaches the header", async () => {
  mount({
    trace_ids: ["only-in-the-gap", "also-on-a-row"],
    events: [
      phase("2026-09-13T10:01:30Z", 90_000, {}),
      event({
        type: "turn_completed",
        timestamp: "2026-09-13T10:40:00Z",
        trace_id: "also-on-a-row",
      }),
    ],
  });
  // Two traces, so the menu names them numbered rather than as one.
  await openWaysOut();
  expect(await screen.findByText("Trace 1 of 2")).toBeTruthy();
  expect(screen.getByText("Trace 2 of 2")).toBeTruthy();
});

// AND AN EMPTY ANSWER IS NOT "THIS TURN TOUCHED NONE". The seek degrades to an
// empty list rather than failing the read, so an absent value has to fall
// through to the rows rather than blanking a trace the page can see.
test("an empty trace list falls through to the rows", async () => {
  mount({
    trace_ids: [],
    events: [
      event({ type: "turn_completed", timestamp: "2026-09-13T10:40:00Z", trace_id: "from-a-row" }),
    ],
  });
  // One trace, so the menu offers its single unnumbered entry — which it
  // could only have got from the row.
  await openWaysOut();
  expect(await screen.findByRole("menuitem", { name: /^Trace/ })).toBeTruthy();
});

// THE TITLE IS A LEAD, SO THE PANEL STILL PRINTS THE WHOLE TRIGGER.
//
// `TurnBrief` drops its prose where the title already said it, and that
// comparison is exact: `woke === omit`. While the title was the WHOLE string
// it matched whenever the two came from the same place, and the paragraph
// went. Now that `turnTitle` takes only the LEAD sentence, it matches only a
// trigger that IS one sentence — so a longer one prints here in full, with the
// header's own sentence at the front of it.
//
// That is the answer rather than an oversight, and these three cases are what
// pin it. Printing only the tail would open the paragraph mid-thought; dropping
// it would lose everything the lead did not take, which on a turn with no plan
// summary is the only account of itself this screen has. What is still dropped
// is the case the rule was written for — a trigger the title says ALL of.
const ONE_SENTENCE = "Founder asked for the quarterly numbers.";
const MANY = `${ONE_SENTENCE} They want revenue by unit and the headcount behind it.`;

/** The prose paragraphs of the "Woken by" panel — the only ones on this page. */
function briefProse(): string[] {
  return [...document.querySelectorAll("p.t-body.measure")].map((p) => p.textContent ?? "");
}

/** One phase carrying a trigger, and no turn record — so the title is the trigger's. */
function woken(trigger: Record<string, unknown>) {
  return { events: [phase("2026-09-13T10:01:30Z", 90_000, { trigger })] };
}

test("a multi-sentence trigger prints whole, under the title's lead", async () => {
  mount(woken({ id: "e-9", type: "chat_message", summary: MANY }), "context");
  await screen.findByText("Woken by");
  // The header took the lead, and only the lead.
  expect(document.querySelector(".crewlet-object-header__title")?.textContent).toBe(ONE_SENTENCE);
  // And the panel carries the whole thing, that lead included.
  expect(briefProse()).toEqual([MANY]);
});

test("a one-sentence trigger the title says whole is not printed twice", async () => {
  mount(woken({ id: "e-9", type: "chat_message", summary: ONE_SENTENCE }), "context");
  // The panel is still drawn, because it carries the link to the trigger
  // event. What goes is the prose, which is the half the header already is.
  expect(await screen.findByText("Woken by")).toBeTruthy();
  expect(screen.getByRole("link", { name: "the trigger →" })).toBeTruthy();
  expect(document.querySelector(".crewlet-object-header__title")?.textContent).toBe(ONE_SENTENCE);
  expect(briefProse()).toEqual([]);
});

test("…and with nothing else to carry, the panel goes with it", async () => {
  mount(woken({ type: "chat_message", summary: ONE_SENTENCE }), "context");
  // The title is what says this screen rendered its answer at all.
  await waitFor(() =>
    expect(document.querySelector(".crewlet-object-header__title")?.textContent).toBe(ONE_SENTENCE),
  );
  expect(screen.queryByText("Woken by")).toBeNull();
});

/**
 * THE SCREEN SAYS WHICH ATTEMPT IT IS SHOWING, and links the others.
 *
 * A turn id names one RUN (`adr/0017`), so a trigger that failed without
 * reaching outside the engine and was redelivered is several turns — and this
 * page is where every deep link in the product lands. Arriving on the failed
 * attempt with nothing saying a later one succeeded is how a reader concludes
 * the work never happened; arriving on the second with nothing saying it is a
 * retry is how they conclude the company did it twice.
 */
test("a re-run says which attempt it is and links the one before it", async () => {
  mount({
    turn_id: TURN,
    work_key: "wk-1",
    attempts: [
      { turn_id: "run-1", failed: true } as TurnAnswer["attempts"] extends (infer R)[] ? R : never,
      { turn_id: TURN, failed: false } as TurnAnswer["attempts"] extends (infer R)[] ? R : never,
    ],
    events: [phase("2026-09-13T10:00:02Z", 1000)],
  });
  expect(await screen.findByText("attempt 2/2")).toBeTruthy();
  await openWaysOut();
  // The one before it is REACHABLE, not merely announced — and says it
  // failed, so the pair reads as the story it is.
  expect(await screen.findByText(/Attempt 1 \(failed\)/)).toBeTruthy();
});

/** A turn that ran once claims nothing: tagging it "attempt 1/1" would put a
 *  re-run marker on every ordinary turn in the company. */
test("a turn that ran once carries no attempt badge", async () => {
  mount({
    turn_id: TURN,
    work_key: "wk-1",
    attempts: [
      { turn_id: TURN, failed: false } as TurnAnswer["attempts"] extends (infer R)[] ? R : never,
    ],
    events: [phase("2026-09-13T10:00:02Z", 1000)],
  });
  // THE BARRIER IS THE FACT, not a chip beside it. This waited on the page
  // bar's "1 phases" tag, which was the `PHASES 1` fact repeated 40px higher
  // up the screen and went when the header took the turn's state back — so
  // the wait is on the fact itself, which is where the count was always
  // stated.
  // …and the fact rather than the Phases CARD, which is a second element
  // with the same word in it.
  const fact = (await screen.findAllByText("Phase")).find((el) =>
    el.classList.contains("crewlet-fact-line__label"),
  );
  expect(fact?.parentElement?.textContent).toContain("Execute");
  expect(screen.queryByText(/attempt \d+\/\d+/)).toBeNull();
});

/**
 * A ROW IS STYLED BY THE RULE THAT FILED IT.
 *
 * `bandOf` puts a row in "What went wrong" through `isFailed`, which reads the
 * payload's own flag as well as the promoted `failed` column — the first is
 * what a LIVE event carries and the second is all that survives into history,
 * which is why `internal/events` declares the pair once in Go. The row used to
 * style on `event.failed` alone, so a live failure appeared in the panel with
 * no red edge and no glyph: the same turn drawn two ways on one screen.
 */
test("a failure carried only on the payload is still drawn as one", async () => {
  mount({
    events: [
      phase("2026-09-13T10:00:02Z", 1000),
      event({
        type: "provider_fallback",
        timestamp: "2026-09-13T10:00:03Z",
        summary: "default failed (auth) — no provider left in the chain",
        // AS A LIVE EVENT DOES: the flag is on the payload and the promoted
        // column is still false.
        failed: false,
        payload: { turn_id: TURN, failed: true },
      }),
    ],
  });
  const cell = await screen.findByText(/no provider left in the chain/);
  const row = cell.closest<HTMLElement>(".crewlet-data-grid__row");
  expect(row, "the row is not rendered as a turn row").toBeTruthy();
  expect(row!.querySelector("a.crewlet-data-grid__row-link")).toBeTruthy();
  expect(
    row!.dataset.tone,
    "the panel filed it as a failure and the row drew it as ordinary work",
  ).toBe("danger");
});

/**
 * THE PAGE ACCOUNTS FOR ITS WHOLE ANSWER.
 *
 * Every panel on this screen draws a subset of the turn's rows, and on an
 * ordinary turn most of the answer is absorbed: a start and a record per
 * phase, plus both halves of the turn's own record. `ABSORBED` has named a
 * destination per type all along and `Story.absorbed` said it was counted "so
 * the screen can say where they went" — and no screen said, so the rows
 * stopped at the band. A row the query returned and the page silently dropped
 * is indistinguishable from a row the store never held, which is the one
 * shape this page was rebuilt to stop repeating.
 */
test("the rows it does not list are accounted for, by where each went", async () => {
  // A SELF-ITERATING TURN, so the rows and the kinds of row are different
  // numbers: five absorbed rows of three types. A note counting its own lines
  // would read "3" here and be wrong about the only thing it is for.
  mount({
    events: [
      event({
        type: "agent_phase_started",
        timestamp: "2026-09-13T10:00:01Z",
        payload: { turn_id: TURN, phase: "execute", iteration: 1 },
      }),
      phase("2026-09-13T10:00:02Z", 1000),
      event({
        type: "agent_phase_started",
        timestamp: "2026-09-13T10:00:03Z",
        payload: { turn_id: TURN, phase: "execute", iteration: 2 },
      }),
      phase("2026-09-13T10:00:04Z", 1000, { iteration: 2 }),
      event({
        type: "turn_completed",
        timestamp: "2026-09-13T10:00:05Z",
        payload: { turn_id: TURN, duration_ms: 2000 },
      }),
    ],
  });
  // THE COUNT IS THE ANSWER TO "is that everything?", and it is on the
  // trigger, so a reader gets it without opening anything.
  const trigger = await screen.findByRole("button", { name: /Already on this page/ });
  expect(trigger.textContent, "the trigger does not count the rows it stands for").toContain("5");
  // WHERE EACH WENT is the answer to the next question, and it is the map's
  // own words rather than a paraphrase of them beside it.
  fireEvent.click(trigger);
  const row = screen.getByText("agent_phase_started").parentElement!;
  expect(row.textContent, "a repeated type does not say how many it stands for").toContain("2");
  expect(screen.getByText(ABSORBED.agent_phase_started!)).toBeTruthy();
  expect(screen.getByText(ABSORBED.agent_phase_completed!)).toBeTruthy();
  expect(screen.getByText(ABSORBED.turn_completed!)).toBeTruthy();
});

/**
 * A TURN WITH NO PHASE YET IS STILL SOMEBODY'S.
 *
 * The engine publishes `agent_turn_started` before the turn gathers its
 * context, so on a turn deep-linked while it does — or one that died doing it
 * — the opening record is the only row the answer holds. The header read its
 * seat and what woke it off the phases alone, and headed that turn "Turn", run
 * by "the engine". `ABSORBED` files the record into the header, and this is
 * the header keeping that claim.
 */
test("a turn with only its opening record is headed by its seat and its wake", async () => {
  const opening = event({
    type: "agent_turn_started",
    // Not the phases' `actor` fallback: the seat is read off the record.
    actor: "",
    payload: {
      turn_id: TURN,
      role: "CEO",
      agent_handle: "ceo",
      trigger: { type: "external_notification", summary: "Ana asked for the numbers" },
      started_at: "2026-09-13T10:00:00Z",
      resumed: false,
    },
  });
  mount({ events: [opening] });
  await waitFor(() =>
    expect(document.querySelector(".crewlet-object-header__title")?.textContent).toBe(
      "Ana asked for the numbers",
    ),
  );
  // THE SEAT IS THE TRAIL'S on the page (see crumbs.test.tsx) and a fact on
  // the rail, which has no trail: read off the record, never "the engine".
  cleanup();
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({ turn_id: TURN, events: [opening], truncated: false, nodes: [] })
      : Promise.resolve({});
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <TurnPeek turnId={TURN} />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  await waitFor(() => {
    const head = document.querySelector(".crewlet-object-header")?.textContent ?? "";
    expect(head, "the rail named no seat for a turn whose record names one").toContain("CEO");
    expect(head).not.toContain("the engine");
  });
  // AND THE ROW IS NOT "ALREADY ON THIS PAGE": the opening record is what the
  // turn was GIVEN, which the header, the trail and the Context tab read.
  expect(screen.queryByRole("button", { name: /Already on this page/ })).toBeNull();
});

/**
 * A RESUMED SEGMENT DOES NOT RENAME THE TURN. A turn parked on its executor
 * publishes a start per segment under one id, and a segment's wake is the box's completion
 * rather than what asked for the work — so where both are held, the header is
 * the dispatch's.
 */
test("the dispatch's opening record heads the turn over a resumed segment's", async () => {
  mount({
    events: [
      event({
        type: "agent_turn_started",
        timestamp: "2026-09-13T10:00:00Z",
        payload: {
          turn_id: TURN,
          role: "CEO",
          trigger: { type: "external_notification", summary: "Ana asked for the numbers" },
          resumed: false,
        },
      }),
      event({
        type: "agent_turn_started",
        timestamp: "2026-09-13T10:05:00Z",
        payload: {
          turn_id: TURN,
          role: "CEO",
          trigger: { type: "executor_finished", summary: "the box finished" },
          resumed: true,
        },
      }),
    ],
  });
  await waitFor(() =>
    expect(document.querySelector(".crewlet-object-header__title")?.textContent).toBe(
      "Ana asked for the numbers",
    ),
  );
});

/** A turn whose every row is a row of its own has nothing to account for, and
 *  a panel that is always present is a panel nobody reads — the same reason
 *  "What went wrong" is absent on a healthy turn. */
test("a turn with nothing absorbed draws no such note", async () => {
  mount({
    events: [
      event({
        type: "provider_fallback",
        timestamp: "2026-09-13T10:00:03Z",
        summary: "default failed (auth) — no provider left in the chain",
        payload: { turn_id: TURN, failed: true },
      }),
    ],
  });
  await screen.findByText(/no provider left in the chain/);
  expect(screen.queryByRole("button", { name: /Already on this page/ })).toBeNull();
});

// A RUNNING TURN'S PHASES MOVE ITS ANSWER, and a move never gives up the read
// out: the phases that land while it is out are answered by one read after it,
// and its answer lands. Given up on every phase, a turn whose phases landed
// faster than its read's round trip was not read again while it ran.
// Mutation: ask the turn again through `refetch`, and every phase gives the
// read out up for another: five reads where two are out.
test("phases that land while the turn's read is out cost one read after it, and that read lands", async () => {
  onTab("timeline");
  const store = new Store();
  const socket = new LiveSocket(store);
  const held: (() => void)[] = [];
  let hold = false;
  let truncated = false;
  let asked = 0;
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) => {
    if (what !== "turn") return Promise.resolve({});
    asked++;
    const answer = {
      turn_id: TURN,
      nodes: [],
      events: [phase("2026-09-13T10:01:30Z", 90_000)],
      truncated,
    };
    return hold
      ? new Promise((resolve) => held.push(() => resolve(answer)))
      : Promise.resolve(answer);
  };
  frame(store, socket);
  await waitFor(() => expect(asked).toBe(1));
  hold = true;
  truncated = true;
  for (let second = 10; second < 14; second++) {
    act(() => store.applyEvent({ ...phase(`2026-09-13T10:02:${second}Z`, 1_000), failed: false }));
  }
  await settled(() => asked);
  expect(asked, "the first phase's read, still out").toBe(2);
  hold = false;
  await act(async () => held.shift()?.());
  await settled(() => asked);
  expect(screen.getByText(/middle not shown/), "the read out lands").toBeTruthy();
  expect(asked, "and one read after it, for the phases it was sent before").toBe(3);
});

// WHAT SOMEBODY WRITES IN A DRAFT ISSUE IS THEIRS WHATEVER ELSE THE PAGE DOES: a read
// again that fails draws the refusal above it and leaves the field they are in; a
// tab looked at and left, and a card folded and opened, give it back as they left it.
//
// Mutations, each red: offer no draft on this page; draw the refusal in the turn's
// place; keep nothing of what was written.
test("a draft issue somebody is writing outlives a failed read, a tab and a fold", async () => {
  onTab("transcript");
  const store = new Store();
  const socket = new LiveSocket(store);
  const review = phase("2026-09-13T10:05:00Z", 5_000, {
    phase: "review",
    step_marks: [
      {
        step: { tool: "mcp__crewlet__work_update", made: 1, failed: 1, last: "no such column" },
        cause: "crewlet",
      },
    ],
  });
  let refuses = false;
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what !== "turn"
      ? Promise.resolve({})
      : refuses
        ? Promise.reject(new QueryError("timeout"))
        : Promise.resolve({ turn_id: TURN, nodes: [], events: [review], truncated: false });
  frame(store, socket);
  fireEvent.click(await screen.findByRole("button", { name: "Draft an issue for Crewlet" }));
  const title = () => screen.queryByRole<HTMLInputElement>("textbox", { name: "Title" });
  const written = title()!;
  fireEvent.change(written, { target: { value: "Mine." } });

  refuses = true;
  const next = phase("2026-09-13T10:06:00Z", 1_000, { iteration: 2 });
  act(() => store.applyEvent({ ...next, failed: false }));
  expect(await screen.findByRole("button", { name: "Try again" })).toBeTruthy();
  expect(title()).toBe(written);

  for (const [away, back] of [
    [
      () => fireEvent.click(screen.getByRole("tab", { name: "Timeline" })),
      () => fireEvent.click(screen.getByRole("tab", { name: "Transcript" })),
    ],
    [fold, fold],
  ] as const) {
    away();
    await waitFor(() => expect(title()).toBeNull());
    back();
    await waitFor(() => expect(title()?.value).toBe("Mine."));
  }
});

/** Press the head of the review's card, which folds it or opens it again. */
function fold() {
  fireEvent.click(
    [...document.querySelectorAll(".phase-head")].find((h) => /review/i.test(h.textContent!))!,
  );
}

/** A record of a person's hold of the browser, as the engine's own type writes it. */
const HELD = engineFile<Record<string, Record<string, unknown>>>(
  "internal/events/types/testdata/browser_holds.json",
)["released"]!;

/** An event as the feed brings it. */
const pushed = (e: EventRecord) => ({ ...e, failed: false });

/** The feed's word that an event log wrote `record`, a row of `turn`. */
function written(turn: string, record: string, type = "agent_turn_browser_held") {
  return pushed(
    event({
      type: RECORDED_EVENT_TYPE,
      id: `recorded-${record}`,
      category: "",
      payload: { record_id: record, record_type: type, turn_id: turn },
    }),
  );
}

// A PERSON'S HOLD OF THE BROWSER IS RECORDED WITH NO PHASE OF THE TURN, so an
// open trace asks for its turn again as the feed brings an event log's word
// that it wrote that record, which comes once the row can be read: the answer
// then has it. Not for the record as the stream carries it, before any log may
// have written it, nor another turn's word, nor any other event; and a reader
// on another turn asks nothing for this one's.
//
// Mutations, each red: ask on no word; ask on every turn's word; ask as the
// stream carries the record; match a word by its record rather than its turn.
test("an open trace asks for its turn again as the feed says a hold's record of it was written", async () => {
  onTab("timeline");
  const OTHER = "t-78";
  const store = new Store();
  const socket = new LiveSocket(store);
  const asked: Record<string, number> = {};
  const held = event({
    type: "agent_turn_browser_held",
    id: "held-1",
    category: "system",
    timestamp: "2026-09-13T10:03:00Z",
    payload: { ...HELD, turn_id: TURN, launch_id: "L1" },
  });
  let events = [launched("2026-09-13T10:01:20Z")];
  (
    socket as unknown as { query: (what: string, p: { turn_id: string }) => Promise<unknown> }
  ).query = (what, p) => {
    if (what !== "turn") return Promise.resolve({});
    asked[p.turn_id] = (asked[p.turn_id] ?? 0) + 1;
    return Promise.resolve({
      turn_id: p.turn_id,
      nodes: [],
      events: p.turn_id === TURN ? events : [],
      truncated: false,
    });
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <TurnScreen turnId={TURN} />
          <TurnPeek turnId={OTHER} />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  await waitFor(() => expect(asked).toEqual({ [TURN]: 1, [OTHER]: 1 }));

  act(() => {
    store.applyEvent(pushed(held));
    store.applyEvent(written("t-79", "held-9"));
    store.applyEvent(
      pushed(event({ type: "agent_turn_steered", category: "system", payload: { turn_id: TURN } })),
    );
  });
  await settled(() => asked[TURN] ?? 0);
  expect(asked, "asked for a record the stream carried, or another's word").toEqual({
    [TURN]: 1,
    [OTHER]: 1,
  });
  expect(document.querySelectorAll(".browser-hold")).toHaveLength(0);

  events = [...events, held];
  act(() => store.applyEvent(written(TURN, "held-1")));
  await settled(() => asked[TURN] ?? 0);
  expect(asked, "this turn's trace alone asks once").toEqual({ [TURN]: 2, [OTHER]: 1 });
  expect(document.querySelectorAll(".browser-hold"), "and its answer has the hold").toHaveLength(1);
});

// ---------------------------------------------------------------------------
// Steer
// ---------------------------------------------------------------------------

/** Mount over a seat whose live overlay places it on this turn, at `stage`. */
function onTurn(stage: "phase" | "parked") {
  const store = new Store();
  store.applySeats([
    {
      id: "ceo",
      agent_id: "ceo",
      role: "CEO",
      handle: "ceo",
      turns: [{ turn_id: TURN, started_at: "2026-09-13T10:00:00Z", stage }],
    },
  ] as never);
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({
          turn_id: TURN,
          nodes: [],
          events: [phase("2026-09-13T10:01:30Z", 90_000)],
          truncated: false,
        })
      : Promise.resolve({});
  frame(store, socket);
}

// THE STATUS SAYS WHERE THE TURN IS, running or parked, beside its title.
test("a running turn says so beside its title, and a parked one says what it waits on", async () => {
  onTurn("phase");
  expect(await screen.findByText(/^Running/)).toBeTruthy();
  cleanup();
  onTurn("parked");
  expect(await screen.findByText(/^Parked while its executor runs/)).toBeTruthy();
});

// NEITHER RUNNING NOR ENDED IS A STATE, and the header says it. A turn whose
// node stopped before it closed has no seat on it and no closing record, and
// the header drew no mark at all beside a turns list reading "Not settled".
//
// AND ONLY WHILE THE OVERLAY CAN SEE THE SEATS: a view with no live
// connection has no seat to ask, and "no seat is on it" is then not an answer.
test("a turn nobody is running and nothing closed says it has not settled", async () => {
  const events = [
    event({
      type: "agent_turn_started",
      payload: { turn_id: TURN, role: "CEO", started_at: "2026-09-13T10:00:00Z" },
    }),
  ];
  onTab("transcript");
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({ turn_id: TURN, events, truncated: false, nodes: [] })
      : Promise.resolve({});
  frame(store, socket);
  // THE ANSWER IS IN — the Timeline's rows are drawn from it — and still no
  // claim is made about who is running the turn.
  await waitFor(() => expect(screen.queryByLabelText("Loading the turn")).toBeNull());
  await afterMicrotasks();
  expect(screen.queryByText("not settled"), "a disconnected view guessed").toBeNull();
  act(() => store.setConnected(true));
  expect(await screen.findByText("not settled")).toBeTruthy();
  cleanup();
  onTurn("phase");
  expect(await screen.findByText(/^Running/)).toBeTruthy();
  expect(screen.queryByText("not settled")).toBeNull();
});

// THE BAR HOLDS THE TURN'S OWN CONTROLS, and the rest is one menu. "Copy" sat
// beside the frame's "Copy link" meaning something else, and with Download the
// bar was eight controls — scrolled half off a phone's edge, where everything
// but Steer now folds into the frame's "More".
test("the turn as JSON is in the page bar's menu, and only Steer stays on a phone", async () => {
  onTurn("phase");
  const steer = await screen.findByRole("button", { name: /Steer/ });
  expect(steer.closest(".page-action-folds")).toBeNull();
  expect(screen.queryByRole("button", { name: /^Copy$/ })).toBeNull();
  expect(screen.queryByRole("button", { name: /^Download$/ })).toBeNull();
  const more = screen.getByRole("button", { name: /More on this turn/ });
  expect(more.closest(".page-action-folds")).not.toBeNull();
  fireEvent.click(more);
  expect(await screen.findByRole("menuitem", { name: /Download turn as JSON/ })).toBeTruthy();
  expect(screen.getByRole("menuitem", { name: /Copy turn as JSON/ })).toBeTruthy();
});

// A TURN ON THE TASK THAT DID NOT CLAIM ITS KEY opens that task. A turn's work
// item carries no collision flag, so its key may be one another task claimed
// first; Open task goes by the Worklet task's id, which opens it whoever holds
// the key, and never by the key, which opened the claimant.
//
// ANOTHER TRACKER'S ITEM IS NO TASK HERE, and is offered none: Worklet may have one
// of the same key. Mutation: open it by its key, and this fails.
test("Open task opens the task the turn is charged to by its id, and no other tracker's item", async () => {
  const on = (work_item: Record<string, string>) => ({
    events: [
      event({
        type: "agent_turn_started",
        payload: {
          turn_id: TURN,
          role: "CEO",
          agent_handle: "ceo",
          work_item: { key: "ENG-7", project: "ENG", ...work_item },
          started_at: "2026-09-13T10:00:00Z",
          resumed: false,
        },
      }),
    ],
  });
  mount(on({ backend: "native", id: "t-dup" }));
  fireEvent.click(await screen.findByRole("button", { name: "Open task" }));
  expect(location.hash).toBe("#/worklet/t-dup");
  cleanup();

  mount(on({ backend: "desk", id: "10042" }));
  await screen.findByText("No phase completed.");
  expect(screen.queryByRole("button", { name: "Open task" })).toBeNull();
});

// ---------------------------------------------------------------------------
// Watching it live
// ---------------------------------------------------------------------------

/** The seat's push while it runs this turn's `phase`, as the projection sends it. */
function runningSeat(phase: string) {
  return {
    id: "ceo",
    agent_id: "ceo",
    role: "CEO",
    handle: "ceo",
    activity: "working",
    turns: [{ turn_id: TURN, started_at: "2026-09-13T10:00:00Z", stage: "phase" }],
    live_calls: [
      {
        versions: ZERO_VERSIONS,
        turn_id: TURN,
        phase,
        iteration: 1,
        model: "claude-sonnet-5",
        in_progress: true,
        round_num: 0,
        rounds_used: 1,
        max_rounds: 25,
        started_at: "2026-09-13T10:01:00Z",
        updated_at: "2026-09-13T10:01:30Z",
        input_tokens: 0,
        output_tokens: 0,
        total_tokens: 0,
      },
    ],
  };
}

/** Each phase card on the Transcript: its phase, whether it is live, whether it is open. */
function cards() {
  return [...document.querySelectorAll(".phase-card")].map((card) => ({
    phase: card.querySelector(".phase-head")?.textContent ?? "",
    live: card.classList.contains("live"),
    open: card.querySelector(".phase-body") !== null,
  }));
}

test("a watch link's tab is one the page has", () => {
  expect(TURN_TABS as readonly string[]).toContain(WATCH_TAB);
});

// A WATCH LINK LANDS ON THE PHASE THE TURN IS ON, OPEN. With the first card the
// only open one, it opened on the earlier round that ended minutes ago and
// the review the reader came to watch was a closed row two cards under it.
test("a watch link lands on the transcript with the running phase open", async () => {
  location.hash = watchHref(TURN);
  const store = new Store();
  store.applySeats([runningSeat("review")] as never);
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({
          turn_id: TURN,
          nodes: [],
          events: [
            phase("2026-09-13T10:00:20Z", 20_000, { phase: "execute", iteration: 0 }),
            phase("2026-09-13T10:00:40Z", 20_000, { phase: "execute" }),
          ],
          truncated: false,
        })
      : Promise.resolve({});
  frame(store, socket);
  await waitFor(() => expect(cards()).toHaveLength(3));
  expect(screen.getByRole("tab", { selected: true }).textContent).toBe("Transcript");
  // NOT THE FIRST CARD, or "the first is open" would pass this for nothing.
  expect(cards()[0]?.live).toBe(false);
  expect(cards().find((c) => c.live)?.open, "the running phase is open").toBe(true);
  // AND THE FIRST STAYS OPEN, as it always was, and a settled one after it shut.
  expect(
    cards()
      .filter((c) => !c.live)
      .map((c) => c.open),
  ).toEqual([true, false]);
});

/**
 * Mount on a watch link over the seat's push and the turn's stored events,
 * answering `executor_tail` with `tail` — the page a reader lands on.
 */
function mountWatching(
  seat: Record<string, unknown>,
  events: EventRecord[],
  tail?: unknown,
  browser?: unknown,
) {
  location.hash = watchHref(TURN);
  const store = new Store();
  // THE ROSTER FIRST, as the engine sends it — its overlay merged in — since
  // a later push for a seat the roster does not hold is dropped.
  store.applySeats([seat] as never);
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({ turn_id: TURN, events, truncated: false, nodes: [] })
      : what === "executor_tail" && tail
        ? Promise.resolve(tail)
        : what === "executor_browser" && browser
          ? Promise.resolve(browser)
          : Promise.resolve({});
  frame(store, socket);
  return store;
}

/** The phase cards' headers, in the order the Transcript draws them. */
const heads = () => [...document.querySelectorAll<HTMLElement>(".phase-card .phase-head")];

// A PHASE THAT GOES LIVE WHILE THE PAGE IS OPEN is a new card, and it mounts
// open; a settled card the reader CLOSED stays closed through the push that
// brought it, because a card's open state is latched at mount and is the
// reader's after it.
test("a phase that starts while the transcript is open arrives open, and a card the reader closed stays closed", async () => {
  const store = mountWatching({ ...runningSeat("execute"), live_calls: [] }, [
    phase("2026-09-13T10:00:20Z", 20_000, { phase: "execute", iteration: 0 }),
    phase("2026-09-13T10:00:40Z", 20_000, { phase: "execute" }),
  ]);
  await waitFor(() => expect(cards()).toHaveLength(2));
  expect(cards().map((c) => c.open)).toEqual([true, false]);
  fireEvent.click(heads()[0]!);
  expect(
    cards().map((c) => c.open),
    "the reader closed the first",
  ).toEqual([false, false]);
  act(() => store.applyAgents([runningSeat("review")] as never));
  await waitFor(() => expect(cards()).toHaveLength(3));
  expect(cards().find((c) => c.live)?.open, "the phase that started is open").toBe(true);
  expect(
    cards()
      .filter((c) => !c.live)
      .map((c) => c.open),
    "the card the reader closed is still closed",
  ).toEqual([false, false]);
});

// THE LIVE CARD IS THE READER'S ONCE IT IS DRAWN. Two pushes land every tool
// round, and a card re-seeded from "it is live" on each would reopen what the
// reader had just closed, twice a round, for the rest of the phase.
test("a live card the reader closed stays closed when the next round's push lands", async () => {
  const store = mountWatching(runningSeat("execute"), [
    phase("2026-09-13T10:00:20Z", 20_000, { phase: "execute", iteration: 0 }),
  ]);
  await waitFor(() => expect(cards()).toHaveLength(2));
  const live = () => document.querySelector<HTMLElement>(".phase-card.live");
  expect(live()?.querySelector(".phase-body"), "it lands open").not.toBeNull();
  fireEvent.click(live()!.querySelector<HTMLElement>(".phase-head")!);
  expect(live()?.querySelector(".phase-body")).toBeNull();
  const next = runningSeat("execute");
  act(() =>
    store.applyAgents([
      {
        ...next,
        live_calls: [
          { ...next.live_calls![0]!, rounds_used: 2, updated_at: "2026-09-13T10:01:40Z" },
        ],
      },
    ] as never),
  );
  await waitFor(() => expect(document.body.textContent).toContain("round"));
  expect(live(), "still the live phase").not.toBeNull();
  expect(live()?.querySelector(".phase-body"), "and still closed").toBeNull();
});

// A LIVE PHASE THAT COMPLETES KEEPS ITS CARD, AND THE CARD STAYS OPEN. The
// durable record replaces the live one under the same `turn|phase|iteration`
// key, so the card is not remounted; and it latched open at mount, so the
// transcript the reader was following does not shut the moment it ends.
test("a live phase that completes keeps its card, open", async () => {
  const store = mountWatching(runningSeat("execute"), [
    phase("2026-09-13T10:00:20Z", 20_000, { phase: "execute", iteration: 0 }),
  ]);
  await waitFor(() => expect(cards()).toHaveLength(2));
  const card = document.querySelector(".phase-card.live");
  expect(card?.querySelector(".phase-body")).not.toBeNull();
  // THE ORDER THE ENGINE SENDS THEM IN: the record first, then the push that
  // clears the call while the turn is between phases.
  act(() => {
    store.applyEvent({
      ...phase("2026-09-13T10:01:50Z", 50_000, { phase: "execute" }),
      failed: false,
    } as never);
    store.applyAgents([{ ...runningSeat("review"), live_calls: [] }] as never);
  });
  await waitFor(() => expect(document.querySelector(".phase-card.live")).toBeNull());
  expect(cards()).toHaveLength(2);
  const after = document.querySelectorAll(".phase-card")[1];
  expect(after, "the same card, not a remount").toBe(card);
  expect(after?.querySelector(".phase-body"), "and still open").not.toBeNull();
});

// ---------------------------------------------------------------------------
// A parked turn, watched
// ---------------------------------------------------------------------------

/** The seat's push while its turn is parked on its executor: working, no call. */
function parkedSeat() {
  return {
    id: "ceo",
    agent_id: "ceo",
    role: "CEO",
    handle: "ceo",
    activity: "working",
    turns: [{ turn_id: TURN, started_at: "2026-09-13T10:00:00Z", stage: "parked" }],
    live_calls: [],
  };
}

/**
 * The run the executor launched before it parked, as the engine announces it,
 * with a browser of the state given.
 */
function launched(at: string, launchId = "L1", browser?: string) {
  return event({
    type: "executor_launched",
    timestamp: at,
    payload: {
      turn_id: TURN,
      launch_id: launchId,
      started_at: at,
      harness: "claude-code",
      ...(browser ? { browser: { state: browser } } : {}),
    },
  });
}

const TAIL = {
  outcome: "tail",
  turn_id: TURN,
  launch_id: "L1",
  node: "node-b",
  output: {
    text: "running go test ./provisioner/...",
    source: "transcript",
    cut: false,
    as_of: "2026-09-13T10:05:00Z",
    finished: false,
    reset: true,
    epoch: "transcript@0",
    start: 0,
    end: 33,
    digest: "d33",
  },
};

// A PARKED TURN'S LIVE WORK IS ITS EXECUTOR, and a watch link — every one of
// them lands on this tab — finds it here: the executor's live output, the way
// to the executor's own page, and the executor's card it parked in. The page
// had no phase live, so it was a Transcript with nothing moving on it and no
// way to the thing that was.
test("a parked turn's transcript draws its executor live, with a way to its page", async () => {
  mountWatching(
    parkedSeat(),
    [phase("2026-09-13T10:01:30Z", 90_000), launched("2026-09-13T10:01:20Z")],
    TAIL,
  );
  expect(await screen.findByText("running go test ./provisioner/...")).toBeTruthy();
  const run = screen.getByText("Executor").closest(".crewlet-card") as HTMLElement;
  expect(run.textContent).toContain("claude-code");
  expect(within(run).getByRole("link", { name: "Open the executor" }).getAttribute("href")).toBe(
    "#/live/executors/t-77",
  );
});

// THE PHASE IT PARKED IN IS OPEN, which is not the first card on a later
// iteration: the executor that launched is the newest execute.
test("a parked turn on its second iteration opens the executor it parked in", async () => {
  mountWatching(
    parkedSeat(),
    [
      phase("2026-09-13T10:01:00Z", 60_000),
      phase("2026-09-13T10:01:30Z", 30_000, { phase: "review", decision: "self_iterate" }),
      phase("2026-09-13T10:03:00Z", 60_000, { iteration: 2 }),
      launched("2026-09-13T10:02:50Z"),
    ],
    TAIL,
  );
  await waitFor(() => expect(cards()).toHaveLength(3));
  expect(cards().map((c) => c.open)).toEqual([true, false, true]);
});

/** The parked launch's browser, kept with its box: nothing to stream. */
const KEPT_BROWSER = {
  v: 1,
  turn_id: TURN,
  launch_id: "L1",
  outcome: "box_paused",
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
  running: "",
  checkin: null,
  relay_seen: null,
  watchers: [],
  watchers_more: 0,
  control: null,
  may_control: false,
};

// A PARKED TURN'S LAUNCH WITH A BROWSER is watched in its Executor card, after
// the live output, the order the run's own page and the trace keep: what the
// run says, then what its browser shows. A launch with none draws no panel.
//
// Mutations: draw the panel before the live output; draw it for a launch whose
// announcement names no browser.
test("a parked turn's Executor card draws its launch's browser after the live output", async () => {
  mountWatching(
    parkedSeat(),
    [phase("2026-09-13T10:01:30Z", 90_000), launched("2026-09-13T10:01:20Z", "L1", "ready")],
    TAIL,
    KEPT_BROWSER,
  );
  expect(await screen.findByText("running go test ./provisioner/...")).toBeTruthy();
  const card = screen.getByText("Executor").closest(".crewlet-card") as HTMLElement;
  const output = card.querySelector(".live-output")!;
  const panel = await waitFor(() => card.querySelector(".browser-panel")!);
  expect(panel).toBeTruthy();
  expect(output.compareDocumentPosition(panel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  cleanup();

  mountWatching(
    parkedSeat(),
    [phase("2026-09-13T10:01:30Z", 90_000), launched("2026-09-13T10:01:20Z")],
    TAIL,
    KEPT_BROWSER,
  );
  expect(await screen.findByText("running go test ./provisioner/...")).toBeTruthy();
  expect(document.querySelector(".browser-panel")).toBeNull();
});

// A LAUNCH WHOSE ANNOUNCEMENT HAS NOT BEEN READ YET is still said to be out:
// the stage moves on the push, and the answer naming the launch is a refetch
// behind.
test("a parked turn whose launch is not announced yet says it is reading it", async () => {
  mountWatching(parkedSeat(), [phase("2026-09-13T10:01:30Z", 90_000)]);
  expect(await screen.findByText("Finding its launch…")).toBeTruthy();
});

// ---------------------------------------------------------------------------
// Where a watch link lands
// ---------------------------------------------------------------------------

/**
 * The shell's scroller, standing in for the frame: `top`/`bottom` are its
 * box, and its `scrollTop` is a plain value this test can read back.
 */
function scroller(scrollTop: number) {
  const el = document.createElement("div");
  el.id = "screen-scroll";
  Object.defineProperty(el, "scrollTop", { value: scrollTop, writable: true });
  document.body.appendChild(el);
  return el;
}

/** Place every element: the scroller's box, and the tailing ledger's. */
function layout(view: { top: number; bottom: number }, ledger: { top: number; bottom: number }) {
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement,
  ) {
    const box = this.id === "screen-scroll" ? view : this.matches(".tail-scroll") ? ledger : null;
    const { top, bottom } = box ?? { top: 0, bottom: 0 };
    return {
      top,
      bottom,
      left: 0,
      right: 0,
      width: 0,
      height: bottom - top,
      x: 0,
      y: top,
      toJSON() {},
    };
  });
}

/** The seat running execute with one round written, so its ledger is drawn. */
function oneRoundIn() {
  const seat = runningSeat("execute");
  return {
    ...seat,
    live_calls: [
      {
        ...seat.live_calls![0]!,
        tool_executions: [
          {
            name: "knowledge.search",
            round: 1,
            arguments: { q: "retry backoff" },
            result: "",
            success: true,
            started_at: "2026-09-13T10:01:10Z",
            duration_ms: 300,
          },
        ],
      },
    ],
  };
}

/**
 * Runs, on the case's frame clock, every frame the page has asked for and
 * every frame those ask for in turn, until the page's work has settled with
 * none pending: the reveal the answer's render asked for, and the router's
 * scroll restoration, which asks itself again until the scroll holds.
 *
 * A FRAME THAT MOVED NOTHING is judged once no frame is left, never after a
 * count of real frames, which a reveal one frame deeper outruns. AN ENDLESS
 * CHAIN FAILS, naming its frame, rather than hanging the case: one asked
 * again inside its frame at the faked clock's loop limit, and one an effect
 * asks again, a round a frame, past the longest chain a screen asks for.
 */
async function framesRun(): Promise<void> {
  const asked = vi.spyOn(globalThis, "requestAnimationFrame");
  try {
    for (let rounds = 0; ; rounds++) {
      await afterMicrotasks();
      if (vi.getTimerCount() === 0) return;
      if (rounds > HOLD_FRAMES) {
        const frame = asked.mock.lastCall?.[0];
        throw new Error(
          `the page still asks for a frame after ${rounds} rounds, more than the scroll ` +
            `hold's ${HOLD_FRAMES} frames: last ${frame?.name || String(frame).split("\n")[0]}`,
        );
      }
      await act(async () => void vi.runAllTimers());
    }
  } finally {
    asked.mockRestore();
  }
}

// AN ENDLESS CHAIN FAILS IN framesRun's WORDS, naming its frame, rather than
// running until the case's bound fails it in the runner's: a page whose
// effect asks for a frame again each time one lands, a round a frame. It asks
// for three frames past the hold and then stops, so a give-up gone or moved
// fails the case rather than hanging it. Mutations: never give up, or a round
// sooner or later, and the case fails.
test("a page that asks for a frame every round is given up on in framesRun's words, naming the frame", async () => {
  vi.useFakeTimers({ toFake: ["requestAnimationFrame", "cancelAnimationFrame"] });
  function AsksEveryRound() {
    const [frames, setFrames] = useState(0);
    useEffect(() => {
      if (frames === HOLD_FRAMES + 3) return;
      const frame = requestAnimationFrame(function askAgain() {
        setFrames(frames + 1);
      });
      return () => cancelAnimationFrame(frame);
    }, [frames]);
    return null;
  }
  render(<AsksEveryRound />);
  await expect(framesRun()).rejects.toThrow(
    `the page still asks for a frame after ${HOLD_FRAMES + 1} rounds, more than the scroll ` +
      `hold's ${HOLD_FRAMES} frames: last askAgain`,
  );
});

// THE ROUND A READER CAME TO WATCH IS ON SCREEN WHEN THEY ARRIVE. The live
// ledger tails its newest round at the bottom of a box as tall as the view,
// and under the header and the cards above it that bottom was below the fold.
test("a watch link brings the live ledger's newest round into view once, as it lands", async () => {
  vi.useFakeTimers({ toFake: ["requestAnimationFrame", "cancelAnimationFrame"] });
  const el = scroller(0);
  layout({ top: 70, bottom: 900 }, { top: 465, bottom: 1262 });
  const store = mountWatching(oneRoundIn(), [
    phase("2026-09-13T10:00:20Z", 20_000, { phase: "execute", iteration: 0 }),
  ]);
  await waitFor(() => expect(cards()).toHaveLength(2));
  expect(document.querySelector(".phase-card.live .tail-scroll.tailing")).not.toBeNull();
  await framesRun();
  expect(el.scrollTop, "the ledger's bottom is at the view's").toBe(362);
  // ONCE: back at the top, a later push moves nothing.
  el.scrollTop = 0;
  const next = oneRoundIn();
  act(() =>
    store.applyAgents([
      { ...next, live_calls: [{ ...next.live_calls![0]!, updated_at: "2026-09-13T10:01:45Z" }] },
    ] as never),
  );
  await framesRun();
  expect(el.scrollTop, "a push is not an arrival").toBe(0);
  el.remove();
});

// AND NEVER UNDER A READER WHO HAS ALREADY MOVED: the page moves only when the
// reader is not reading.
test("a watch link moves nothing once the reader has scrolled", async () => {
  vi.useFakeTimers({ toFake: ["requestAnimationFrame", "cancelAnimationFrame"] });
  const el = scroller(0);
  layout({ top: 70, bottom: 900 }, { top: 465, bottom: 1262 });
  mountWatching(oneRoundIn(), [
    phase("2026-09-13T10:00:20Z", 20_000, { phase: "execute", iteration: 0 }),
  ]);
  // THE READER MOVES while the turn is still being read.
  el.scrollTop = 40;
  await waitFor(() => expect(cards()).toHaveLength(2));
  expect(document.querySelector(".phase-card.live .tail-scroll.tailing")).not.toBeNull();
  await framesRun();
  expect(el.scrollTop).toBe(40);
  el.remove();
});

/**
 * THE RAIL'S PHASE STRIP READS THE RESCUE TOO. A reviewer the engine decided
 * for writes `self_iterate`, the same word a reviewer chooses on purpose — so
 * a strip that glossed the word alone said the reviewer sent the turn back,
 * about a round nothing judged.
 */
test("the rail's phase strip says when the engine decided for the reviewer", async () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  const review = phase("2026-09-13T10:02:00Z", 900, {
    phase: "review",
    decision: "self_iterate",
    rescue_fired: true,
  });
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "turn"
      ? Promise.resolve({ turn_id: TURN, events: [review], truncated: false, nodes: [] })
      : Promise.resolve({});
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <TurnPeek turnId={TURN} />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  expect(await screen.findByText("undecided, sent back")).toBeTruthy();
  expect(screen.queryByText("sent the turn back for another round")).toBeNull();
});

// A TURN THAT PARKED IS READ AT ITS END: it completes once per segment, and the page
// reads the newest, never a middle segment whose review sent the work back.
// Mutation: read the first completion of each type, and the page says nothing landed.
test("a parked turn's outcome and account are its last segment's", async () => {
  const segment = (at: string, outcome: string, summary: string, suspended: boolean) => [
    event({
      type: "agent_turn_completed",
      timestamp: at,
      payload: { turn_id: TURN, failed: false, decision: outcome, suspended },
    }),
    event({
      type: "turn_completed",
      timestamp: at.replace(/Z$/, ".5Z"),
      payload: {
        turn_id: TURN,
        review_outcome: outcome,
        plan_summary: summary,
        suspended,
        duration_ms: 1000,
      },
    }),
  ];
  mount({
    events: [
      phase("2026-09-13T10:00:30Z", 30_000),
      ...segment("2026-09-13T10:01:00Z", "self_iterate", "", true),
      ...segment("2026-09-13T10:30:00Z", "self_iterate", "Nothing landed this turn.", true),
      ...segment("2026-09-13T10:50:00Z", "done", "Artifact published as versions 5 to 8.", false),
    ],
  });
  expect(
    (await screen.findAllByText(/Artifact published as versions 5 to 8/)).length,
  ).toBeGreaterThan(0);
  expect(screen.queryByText(/Nothing landed this turn/)).toBeNull();
  expect(screen.getAllByText("done").length).toBeGreaterThan(0);
});

// WHILE AN EXECUTOR LAUNCH IS STILL OUT — parked waiting for a person's
// approval after stopping to ask, or still running in its box — its tool calls
// are not on any phase record yet. The header must not claim 0 tool calls and
// the Tools tab must not say "This turn called no tool": it says the launch's
// calls are listed once it is collected and links to the executor's page.
test("a parked turn waiting on approval does not claim zero tool calls, and links the executor", async () => {
  mount(
    {
      events: [
        event({
          type: "agent_turn_started",
          timestamp: "2026-09-13T10:00:00Z",
          payload: { turn_id: TURN, role: "CEO", started_at: "2026-09-13T10:00:00Z" },
        }),
        launched("2026-09-13T10:00:05Z", "L1"),
        event({
          type: "agent_turn_completed",
          timestamp: "2026-09-13T10:00:06Z",
          payload: { turn_id: TURN, suspended: true },
        }),
        event({
          type: "turn_completed",
          timestamp: "2026-09-13T10:00:06.5Z",
          payload: { turn_id: TURN, suspended: true, duration_ms: 6_500 },
        }),
        event({
          type: "executor_collected",
          timestamp: "2026-09-13T10:02:00Z",
          payload: {
            turn_id: TURN,
            launch_id: "L1",
            iteration: 1,
            role: "CEO",
            harness: "claude-code",
            input_tokens: 4_000,
            output_tokens: 600,
            total_tokens: 4_600,
            notes: "stopped to ask: approve resolve_incident?",
            duration_ms: 115_000,
          },
        }),
      ],
    },
    "tools",
  );
  // Wait for the turn's answer to land (Tokens is drawn from the launch record).
  expect(await screen.findByText("4,000 in · 600 out")).toBeTruthy();
  expect(screen.queryByText("Tool calls")).toBeNull();
  expect(screen.queryByText("This turn called no tool")).toBeNull();
  expect(screen.getByText(/once it is collected/i)).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open the executor" }).getAttribute("href")).toBe(
    `#/live/executors/${TURN}`,
  );
});

// THE SAME WHILE THE EXECUTOR IS STILL RUNNING IN ITS BOX, AND ONCE COLLECTED
// "This turn called no tool" STAYS FOR A TURN WITH NO LAUNCH OUT.
test("a running executor's Tools tab links the executor, and a settled turn with none says so", async () => {
  mountWatching(
    parkedSeat(),
    [phase("2026-09-13T10:01:30Z", 90_000), launched("2026-09-13T10:01:20Z")],
    TAIL,
  );
  fireEvent.click(await screen.findByRole("tab", { name: "Tools" }));
  expect(await screen.findByText(/once it is collected/i)).toBeTruthy();
  expect(screen.queryByText("This turn called no tool")).toBeNull();
  expect(screen.queryByText("Tool calls")).toBeNull();
  expect(screen.getByRole("link", { name: "Open the executor" }).getAttribute("href")).toBe(
    `#/live/executors/${TURN}`,
  );

  cleanup();
  mount(
    {
      events: [
        phase("2026-09-13T10:01:30Z", 90_000),
        event({
          type: "turn_completed",
          timestamp: "2026-09-13T10:01:31Z",
          payload: { turn_id: TURN, review_outcome: "done", outcome: "delivered" },
        }),
      ],
    },
    "tools",
  );
  expect(await screen.findByText("This turn called no tool")).toBeTruthy();
  const callsFact = screen
    .getAllByText("Tool calls")
    .find((el) => el.classList.contains("crewlet-fact-line__label"));
  expect(callsFact?.parentElement?.textContent).toContain("0");
});

// AN EARLIER ITERATION'S CALLS STAY LISTED WHILE A LATER LAUNCH IS OUT,
// alongside a note and executor link, while the header withholds a partial count.
test("a later launch still out keeps earlier calls on Tools and omits the header count", async () => {
  mountWatching(
    parkedSeat(),
    [
      phase("2026-09-13T10:01:00Z", 60_000, {
        tool_executions: [
          {
            name: "read_incident",
            round: 1,
            arguments: {},
            result: "",
            success: true,
            origin: "mcp:pager",
            started_at: "2026-09-13T10:00:20Z",
            duration_ms: 120,
          },
        ],
      }),
      phase("2026-09-13T10:01:30Z", 30_000, { phase: "review", decision: "self_iterate" }),
      launched("2026-09-13T10:02:00Z", "L2"),
    ],
    TAIL,
  );
  const toolsTab = await screen.findByRole("tab", { name: "Tools" });
  expect(toolsTab.textContent).toBe("Tools");
  fireEvent.click(toolsTab);
  expect(await screen.findByText("read_incident")).toBeTruthy();
  expect(screen.getByText(/once it is collected/i)).toBeTruthy();
  expect(screen.queryByText("Tool calls")).toBeNull();
  expect(screen.getByRole("link", { name: "Open the executor" }).getAttribute("href")).toBe(
    `#/live/executors/${TURN}`,
  );
});
