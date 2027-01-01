/**
 * Live › Now running: what each card says, and what it asks the engine.
 *
 * Every case is a way this screen was wrong before: a second "running now"
 * table of the calls the running turns already drew, a finished phase spliced
 * in under a reader mid-row, a strip counted from whatever the tab happened to
 * hold, a seat filter handed over as a role name two seats share, and an empty
 * state promising a record the engine had deleted.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { Router } from "~/app/router.tsx";
import { FrameReadings } from "~/app/Shell.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { SCREEN_SCROLL_ID } from "~/lib/scroller.ts";
import { TOP_SLACK_PX } from "~/lib/settled.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { EventEnvelope } from "~/protocol/index.ts";
import { LiveNow, liveFilterKeys, stripOf } from "./LiveNow.tsx";
import { parseUrlPatch, urlArgs } from "~/app/assistant/urlAction.ts";
import { ASSISTANT_ACTION_ARGS_MAX_ENUM } from "~/contract/assistant.ts";
import { MAX_LOGIN, SEAT_HANDLE } from "~/contract/identity.ts";
import { actionArgsProblem } from "~/protocol/assistantWire.ts";
import { PHASE_PAGE } from "./RecentPhases.tsx";
import { healthFrame } from "~/test/health.ts";
import { withDerived } from "~/test/org.ts";
import { ZERO_VERSIONS } from "~/test/liveCall.ts";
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
  document.body.innerHTML = "";
  location.hash = "";
});

const JANE = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet", "doclet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
  acts: ["answer_executor"],
};

/** Two unit seats stamped from ONE template: two seats, and the phases they
 *  record carry one role name between them. */
const ORG = {
  name: "Nimbus",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Search Engineer", handle: "eng-search", kind: "agent", role: "Engineer" },
    { name: "Payments Engineer", handle: "eng-payments", kind: "agent", role: "Engineer" },
  ],
  units: [],
};

const ago = (ms: number) => new Date(Date.now() - ms).toISOString();

/** A settled phase record, as `phases` and the push both carry it. */
function phaseEvent(id: string, turn: string, agent: string, over: Record<string, unknown> = {}) {
  return {
    id,
    type: "agent_phase_completed",
    timestamp: ago(60_000),
    source: "Engineer",
    actor: "Engineer",
    summary: "",
    category: "llm",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    failed: false,
    payload: {
      turn_id: turn,
      phase: "execute",
      iteration: 1,
      role: "Engineer",
      agent_id: agent,
      model: "scripted",
      decision: "delivered",
      ...over,
    },
  } as EventEnvelope;
}

type Answer = unknown | ((params: Record<string, unknown>) => unknown);

/** A running turn's row, from the link stretched over it (`LiveTurnRow`). */
const liveRowOf = (link: HTMLElement) => link.closest<HTMLElement>(".live-row")!;

function mount({
  hash = "#/live",
  agents = [],
  answers = {},
  health = healthFrame(),
  snapshot = true,
}: {
  hash?: string;
  agents?: Record<string, unknown>[];
  answers?: Record<string, Answer>;
  health?: ReturnType<typeof healthFrame>;
  /** Whether the socket's first snapshot (the org) has arrived. */
  snapshot?: boolean;
} = {}) {
  location.hash = hash;
  const store = new Store();
  store.applyHealth(health);
  if (snapshot) store.applyOrg(withDerived(ORG) as never);
  store.applySeats(agents as never);
  const socket = new LiveSocket(store);
  const asked: { kind: string; params: Record<string, unknown> }[] = [];
  const base: Record<string, Answer> = {
    viewer: JANE,
    inbox: { handle: "jane", notices: [], primary_reasons: [] },
    executors: { runs: [] },
    phases: { phases: [], next: {}, exhausted: true },
    event_series: {
      bucket: "minute",
      since: ago(3_600_000),
      until: ago(0),
      bars: [],
      total: 0,
      by_category: {},
    },
    events: { events: [], next: null, exhausted: true },
  };
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    asked.push({ kind: what, params: params ?? {} });
    const all = { ...base, ...answers };
    const answer = all[what];
    if (answer === undefined) return Promise.resolve({});
    return Promise.resolve(
      typeof answer === "function"
        ? (answer as (p: Record<string, unknown>) => unknown)(params ?? {})
        : answer,
    );
  }) as typeof socket.query;
  render(
    <ToastProvider>
      <LayerHost>
        <ClientContext.Provider value={{ store, socket }}>
          <FrameReadings>
            <Router>
              <LiveNow />
            </Router>
          </FrameReadings>
        </ClientContext.Provider>
      </LayerHost>
    </ToastProvider>,
  );
  return { store, asked };
}

const cardOf = (title: string) =>
  screen.getByRole("heading", { name: title }).closest(".crewlet-card") as HTMLElement;

/**
 * The Recent phases card once it is the trail's: every seat's settled phases
 * are Admin's, so until the viewer has answered the card is drawn as a lock
 * being checked, and the card that asks for phases replaces it.
 */
async function phasesCard(asked: { kind: string }[]): Promise<HTMLElement> {
  await waitFor(() => expect(asked.some((q) => q.kind === "phases")).toBe(true));
  return cardOf("Recent phases");
}

// A TURN THAT HAS ONLY STARTED IS ON ITS CONTEXT STEP, AND IS TIMED FROM ITS
// START. `agent_turn_started` stamps the turn before any phase runs, so a seat
// gathering its context has a turn and no live call — and the row draws it
// rather than waiting for a first model call to exist.
//
// Mutation: read the current step off `live_call` alone and the row has none.
test("a turn that has only started is on its Context step, timed from its start", async () => {
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        turns: [{ turn_id: "t-start", started_at: ago(125_000), stage: "context" }],
      },
    ],
  });
  const card = cardOf("Running turns");
  const row = liveRowOf(await within(card).findByRole("link", { name: /Search Engineer/ }));
  expect(row.querySelector(".live-row__open")?.getAttribute("href")).toBe("#/live/turns/t-start");
  expect(row.querySelector("[aria-current='step']")?.textContent).toContain("Context");
  expect(row.textContent).toMatch(/2m/);
});

// A SEAT AT WORK ON NO TURN THE ROW NAMES LEADS TO ITS PAGE, which says what it is doing: here the
// one turn named is of a run that can't be closed. Mutations: link a turn's row alone; read that
// turn as the one at work.
test("a working seat with no turn to open opens the seat", async () => {
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        turns: [{ turn_id: "t-over", started_at: ago(900_000), stage: "parked" }],
        ending: { turn_id: "t-over", at: ago(800_000), stuck: true, holds_inbox: false },
      },
    ],
  });
  const card = cardOf("Running turns");
  const row = liveRowOf(await within(card).findByRole("link", { name: /Search Engineer/ }));
  expect(row.querySelector(".live-row__open")?.getAttribute("href")).toBe(
    "#/company/org/seats/eng-search",
  );
  expect(row.textContent).not.toMatch(/15m/);
});

// WHAT WAITS BEHIND A RUNNING TURN IS ON ITS ROW, as the node holding the seat
// counts it: one count of what is queued, with messages from people said first
// and apart in its words. The turn's own mail is not in the count, so a seat
// with nothing else waiting says nothing. THE COUNTS ARE MESSAGES: the row said
// "1 person waiting · 4 waiting", which a company of four read as people.
//
// Mutation: drop the waiting count from the row and neither phrase is drawn.
test("a running turn's row says who and what waits behind it", async () => {
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        turns: [{ turn_id: "t-busy", started_at: ago(60_000), stage: "context" }],
        waiting: { priority: 1, background: 4 },
      },
      {
        agent_id: "a2",
        id: "a2",
        role: "Docs Writer",
        handle: "docs",
        activity: "working",
        turns: [{ turn_id: "t-calm", started_at: ago(60_000), stage: "context" }],
        waiting: { priority: 0, background: 0 },
      },
    ],
  });
  const card = cardOf("Running turns");
  const busy = liveRowOf(await within(card).findByRole("link", { name: /Search Engineer/ }));
  // ONE QUIET COUNT, the words in its tooltip: two tags ran past a narrow card's edge.
  const count = busy.querySelector<HTMLElement>(".live-waiting")!;
  expect(count.querySelector("[aria-hidden]")?.textContent).toBe("· 5 queued");
  expect(count.title).toBe("Queued in its inbox: 1 message from a person · 4 other notices");
  expect(count.textContent).toContain(
    "Queued in its inbox: 1 message from a person · 4 other notices",
  );
  expect(busy.querySelectorAll(".crewlet-tag")).toHaveLength(0);
  const calm = liveRowOf(await within(card).findByRole("link", { name: /Docs Writer/ }));
  expect(calm.textContent).not.toMatch(/queued|waiting/);
});

// AN EXECUTOR IN ITS BOX SAYS WHAT IS QUEUED BEHIND ITS SEAT in the running
// turn's words: one count, and what it counts in its tooltip. It drew
// "79 people waiting · 9 waiting" for a seat four people had written to.
// Mutation: word the priority lane as people again and this goes red.
test("an executor's row in a box says how much is queued in its seat's inbox, as messages", async () => {
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        waiting: { priority: 79, background: 9 },
      },
    ],
    answers: {
      executors: {
        runs: [
          {
            turn_id: "t-box",
            agent_handle: "eng-search",
            role: "Engineer",
            status: "running",
            started_at: ago(600_000),
            updated_at: ago(60_000),
            placement: "local",
            harness: "claude",
            box_exists: true,
          },
        ],
      },
    },
  });
  const card = cardOf("In a box");
  const row = await within(card).findByRole("link", { name: /Search Engineer/ });
  const count = row.querySelector<HTMLElement>("[title^='Queued in its inbox']")!;
  expect(count.title).toBe("Queued in its inbox: 79 messages from people · 9 other notices");
  expect(count.querySelector("[aria-hidden]")?.textContent).toBe(" · 88 queued");
  expect(row.textContent).not.toMatch(/people waiting/);
});

// A ROUND THAT HAS STOPPED MOVING SAYS SO ON ITS OWN ROW, AND A PARKED TURN
// NEVER DOES. The watched-conditions card that used to restate it is gone;
// the mark is beside what it is about.
test("a quiet round is marked on its row, and a parked turn is not", async () => {
  const call = (turn: string) => ({
    turn_id: turn,
    phase: "execute",
    iteration: 1,
    model: "scripted",
    trigger: null,
    prompt: "",
    prompt_messages: null,
    response: "",
    input_tokens: 0,
    output_tokens: 0,
    total_tokens: 0,
    tool_executions: null,
    round_num: 2,
    rounds_used: 2,
    max_rounds: 25,
    in_progress: true,
    started_at: ago(900_000),
    updated_at: ago(700_000),
    versions: ZERO_VERSIONS,
  });
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        turns: [{ turn_id: "t-quiet", started_at: ago(900_000), stage: "execute" }],
        live_calls: [call("t-quiet")],
      },
      {
        agent_id: "a2",
        id: "a2",
        role: "Payments Engineer",
        handle: "eng-payments",
        activity: "working",
        turns: [{ turn_id: "t-parked", started_at: ago(900_000), stage: "parked" }],
        live_calls: [call("t-parked")],
      },
    ],
  });
  const card = cardOf("Running turns");
  const quiet = liveRowOf(await within(card).findByRole("link", { name: /Search Engineer/ }));
  expect(quiet.textContent).toMatch(/stalled/);
  const parked = within(card).getByRole("link", { name: /Payments Engineer/ });
  expect(parked.textContent).not.toMatch(/stalled|no update/);
});

// THE RUNNING AND SETTLED LISTS NEVER SPLICE. A reader scrolled into the
// recent phases is not shoved down by a phase somebody else's turn finished;
// it waits behind a "new phases" button. The phase the reader WATCHED running
// above is the exception: it lands in place the moment it completes.
//
// Mutation: drop `runningKeys` from `RecentPhases`, and the watched phase is
// held behind the button with the other one.
test("a finished phase is held back under a reader, unless it was running above", async () => {
  const scroller = document.createElement("div");
  scroller.id = SCREEN_SCROLL_ID;
  // A READER WHO STAYS SCROLLED: the router restores a remembered position
  // on mount, which would put a plain writable offset back at the top.
  Object.defineProperty(scroller, "scrollTop", { get: () => TOP_SLACK_PX + 40, set: () => {} });
  scroller.scrollTo = () => {};
  document.body.append(scroller);
  const running = {
    id: "a1",
    agent_id: "id-search",
    role: "Search Engineer",
    handle: "eng-search",
    activity: "working",
    turns: [{ turn_id: "t-watched", started_at: ago(60_000), stage: "execute" }],
    live_calls: [
      {
        versions: ZERO_VERSIONS,
        turn_id: "t-watched",
        phase: "execute",
        iteration: 1,
        model: "scripted",
        trigger: null,
        prompt: "",
        prompt_messages: null,
        response: "",
        input_tokens: 0,
        output_tokens: 0,
        total_tokens: 0,
        tool_executions: null,
        round_num: 0,
        rounds_used: 1,
        in_progress: true,
        started_at: ago(60_000),
        updated_at: ago(1_000),
      },
    ],
  };
  const { store, asked } = mount({
    agents: [running],
    answers: {
      phases: { phases: [phaseEvent("p-old", "t-old", "id-search")], next: {}, exhausted: true },
    },
  });
  const card = await phasesCard(asked);
  await within(card).findByText("delivered");
  expect(within(card).getAllByRole("row").length).toBeGreaterThan(0);
  const rowsBefore = card.querySelectorAll("[data-row-index]").length;

  act(() => {
    store.applyEvent(phaseEvent("p-watched", "t-watched", "id-search"));
    store.applyEvent(phaseEvent("p-other", "t-other", "id-payments"));
  });
  // THE WATCHED ONE IS IN; THE OTHER WAITS.
  await waitFor(() =>
    expect(card.querySelectorAll("[data-row-index]").length).toBe(rowsBefore + 1),
  );
  expect(within(card).getByRole("button", { name: "1 new phase. Show" })).toBeTruthy();
});

// ONE SEAT'S PHASES ARE ASKED FOR BY ITS HANDLE, and the ones finishing on
// the push are matched on its id — never the role name the two engineers share.
//
// Mutation: filter the streamed phases on `role`, and the payments engineer's
// phase is listed under the search engineer.
test("the seat filter asks by handle and matches the push by id", async () => {
  const { store, asked } = mount({
    hash: "#/live?seat=eng-search",
    agents: [
      {
        id: "a1",
        agent_id: "id-search",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "idle",
      },
      {
        id: "a2",
        agent_id: "id-payments",
        role: "Payments Engineer",
        handle: "eng-payments",
        activity: "idle",
      },
    ],
  });
  await waitFor(() => expect(asked.some((q) => q.kind === "phases")).toBe(true));
  const phases = asked.find((q) => q.kind === "phases")!.params;
  expect(phases).toMatchObject({ seat: "eng-search", limit: PHASE_PAGE });
  expect(phases).not.toHaveProperty("role");
  expect(asked.find((q) => q.kind === "event_series")?.params).toMatchObject({
    seat: "eng-search",
    bucket: "minute",
  });
  // THE FEED'S ROWS, on the strip and the seat's latest events alike: the
  // unselected card is the live ring, which holds no accounting row, and a
  // seat's card asked without it filled with its spend records after every
  // turn.
  await waitFor(() => expect(asked.some((q) => q.kind === "events")).toBe(true));
  for (const kind of ["event_series", "events"]) {
    expect(asked.find((q) => q.kind === kind)?.params.feed_only, kind).toBe("true");
  }

  act(() => {
    store.applyEvent(phaseEvent("p-mine", "t-mine", "id-search", { decision: "mine" }));
    store.applyEvent(phaseEvent("p-twin", "t-twin", "id-payments", { decision: "twin" }));
  });
  const card = cardOf("Recent phases");
  await within(card).findByText("mine");
  expect(within(card).queryByText("twin")).toBeNull();
});

// A NODE MISSING FROM A SEAT'S LATEST EVENTS IS NAMED TOO. The Activity card
// reads two things of the fleet once a seat is chosen — the count and the
// seat's own events — and only the count's coverage was handed to its note,
// so a short list of a seat's events read as a quiet seat.
//
// Mutation: pass only `series.data?.coverage` to the note, and node-b is not
// named.
test("the Activity card names a node missing from the seat's events", async () => {
  mount({
    hash: "#/live?seat=eng-search",
    answers: {
      events: {
        events: [],
        next: null,
        exhausted: true,
        coverage: {
          complete: false,
          nodes: [
            { id: "node-a", answered: true, error: "" },
            { id: "node-b", answered: false, error: "no answer inside the fleet read budget" },
          ],
        },
      },
    },
  });
  const card = cardOf("Activity");
  const note = await within(card).findByText(/is missing 1 node$/);
  expect(note.closest(".coverage-note")?.textContent).toContain("node-b");
});

// THE LATEST EVENTS ARE THE PUSH when no seat is chosen, seeded at this node's
// boot from every node it could reach: a node the seed missed is named.
//
// Mutation: hand the note the seat's coverage alone, and node-c is not named.
test("the Activity card names a node the live feed was seeded without", async () => {
  mount({
    health: healthFrame({
      seeded_from: {
        complete: false,
        nodes: [
          { id: "node-a", answered: true, error: "" },
          { id: "node-c", answered: false, error: "no answer inside the read budget" },
        ],
      },
    }),
  });
  const card = cardOf("Activity");
  const note = await within(card).findByText(/is missing 1 node$/);
  expect(note.closest(".coverage-note")?.textContent).toContain("node-c");
});

// A LAUNCH IS THE EXECUTOR'S ROW. A collected launch of an executor's run is
// no phase — its round's record is — so its row wears the round's phase word
// with the harness that ran it, its harness's own turns where a phase has rounds, and
// an outcome that says it was collected, with the report it wrote on it. A
// phase filter of `execute` keeps it beside its round's record.
//
// Mutation: read the launch as a phase record, and its row has no phase word
// and a 0 for its rounds; drop the harness badge, and the row reads as a second
// executor.
test("a collected launch is listed as the executor's row", async () => {
  const launch = {
    ...phaseEvent("l-1", "t-1", "id-search"),
    type: "executor_collected",
    category: "system",
    payload: {
      turn_id: "t-1",
      iteration: 1,
      launch_id: "job-1",
      role: "Engineer",
      agent_id: "id-search",
      model: "scripted",
      harness: "claude-code",
      harness_turns: 31,
      total_tokens: 9_700,
      response: "Fixed the flake.\nThe pull request is open.",
    },
  } as EventEnvelope;
  const { asked } = mount({
    hash: "#/live?phase=execute",
    answers: {
      phases: {
        phases: [launch, phaseEvent("p-1", "t-1", "id-search")],
        next: {},
        exhausted: true,
      },
    },
  });
  const card = await phasesCard(asked);
  const collected = await within(card).findByText("collected");
  expect(collected.closest("[title]")?.getAttribute("title")).toBe("Fixed the flake.");
  expect(within(card).getByText("claude-code")).toBeTruthy();
  expect(within(card).getByText("31")).toBeTruthy();
  // AND THE ROUND'S OWN RECORD BESIDE IT, kept by the same phase filter.
  expect(within(card).getByText("delivered")).toBeTruthy();
});

// OLDER IS THE ENGINE'S CURSOR. It paged the event LIST and read every row
// back one `event` at a time — sixty-one round trips for sixty rows.
test("Load older asks phases again with the cursor the page carried", async () => {
  const { asked } = mount({
    answers: {
      phases: (p: Record<string, unknown>) =>
        p.before_id
          ? { phases: [phaseEvent("p-2", "t-2", "id")], next: {}, exhausted: true }
          : {
              phases: [phaseEvent("p-1", "t-1", "id")],
              next: { before_time: "2026-09-28T10:00:00Z", before_id: "p-1" },
              exhausted: false,
            },
    },
  });
  const card = await phasesCard(asked);
  const more = await within(card).findByRole("button", { name: `Load ${PHASE_PAGE} older` });
  // PRESSED ONCE IT CAN BE: the button is drawn, disabled, before the first
  // page has answered with the cursor it continues from, and a press then
  // asks nothing — which a loaded runner reached, and waited out its bound
  // for an older page nobody had asked for.
  await waitFor(() => expect(more.getAttribute("aria-disabled")).not.toBe("true"));
  act(() => more.click());
  await within(card).findByText("Start of the record.");
  const pages = asked.filter((q) => q.kind === "phases");
  expect(pages.at(-1)?.params).toMatchObject({
    before_time: "2026-09-28T10:00:00Z",
    before_id: "p-1",
    limit: PHASE_PAGE,
  });
  expect(asked.some((q) => q.kind === "event")).toBe(false);
});

// AN OLDER PAGE OF PHASES THAT FAILS LEAVES THE CONTROL THAT ASKS IT AGAIN,
// its failure said beside it, never in its place. Mutation: draw the failure
// in the control's place again, and there is no Load older to press.
test("an older page of phases that fails keeps Load older, which asks it again", async () => {
  let failures = 1;
  const { asked } = mount({
    answers: {
      phases: (p: Record<string, unknown>) =>
        p.before_id
          ? failures-- > 0
            ? Promise.reject(new Error("unavailable"))
            : { phases: [phaseEvent("p-2", "t-2", "id")], next: {}, exhausted: true }
          : {
              phases: [phaseEvent("p-1", "t-1", "id")],
              next: { before_time: "2026-09-28T10:00:00Z", before_id: "p-1" },
              exhausted: false,
            },
    },
  });
  const card = await phasesCard(asked);
  const more = () =>
    within(card).getByRole<HTMLButtonElement>("button", { name: `Load ${PHASE_PAGE} older` });
  await waitFor(() => expect(more().disabled).toBe(false));
  act(() => more().click());
  expect(
    await within(card).findByText("Could not read the next page (unavailable). Try again."),
  ).toBeTruthy();
  await waitFor(() => expect(more().disabled).toBe(false));
  act(() => more().click());
  await within(card).findByText("Start of the record.");
  expect(within(card).queryByText(/Could not read the next page/)).toBeNull();
});

// THE EVENT LOG IS A LINK TO THE LOG, carrying the seat. It was a button
// navigating to the path this screen was already on for one release, which
// reloaded Now running.
test("Event log links to the log, with the seat when one is chosen", async () => {
  mount({ hash: "#/live?seat=eng-search" });
  const link = within(cardOf("Activity")).getByRole("link", { name: "Event log" });
  expect(link.getAttribute("href")).toBe("#/live/events?seat=eng-search");
});

// THE EMPTY BOX SAYS WHAT IS TRUE. It promised every finished run was "still
// in the record under Runs" — a settled executor's row is deleted; its record
// is its turn's trace.
test("an empty In a box says where a finished executor's record is", async () => {
  mount();
  await waitFor(() =>
    expect(cardOf("In a box").textContent).toContain(
      "What a finished one did is on its turn’s trace.",
    ),
  );
  expect(cardOf("In a box").textContent).not.toMatch(/still in the record/);
});

// NOTHING IS EMPTY BEFORE THE ENGINE HAS ANSWERED: over a socket that had not
// answered, Live said no seat was mid-turn, nobody was waited on and nothing
// ran in a box. Each card is loading until the snapshot (and, for the
// executors, their query) has answered. Mutation: drop the gate, and the
// empty claims are drawn.
test("no card states its empty copy before the engine has answered", () => {
  mount({ snapshot: false, answers: { executors: () => new Promise(() => {}) } });
  for (const title of ["Running turns", "Waiting on a person", "In a box"]) {
    expect(cardOf(title).textContent, title).toContain("Loading");
  }
  expect(document.body.textContent).not.toMatch(
    /No seat is mid-turn|No executor is waiting on anybody|Nothing is running in a box/,
  );
});

// A RUN PARKED ON A QUESTION IS ANSWERED HERE, and says who it asks.
test("a parked run is a row of Waiting on a person with its audience and Answer", async () => {
  mount({
    answers: {
      executors: {
        runs: [
          {
            turn_id: "t-parked",
            agent_handle: "eng-search",
            role: "Engineer",
            status: "awaiting_clarification",
            question_waits: true,
            question: "Drop the polling fallback?",
            question_context: "",
            audience: "jane",
            audience_handles: ["jane"],
            started_at: ago(3_000_000),
            updated_at: ago(2_000_000),
            paused_at: ago(2_280_000),
            pause_ttl_seconds: 7_200,
            task_description: "fleet map",
            placement: "container",
            harness: "claude",
            box_exists: true,
            // PUT TO THE READER, as the engine states it.
            put_to: ["jane"],
            put_to_you: true,
            may_answer: true,
            needs_you: true,
          },
        ],
      },
    },
  });
  const card = cardOf("Waiting on a person");
  await within(card).findByText(/parked on a question/);
  expect(card.textContent).toContain("Needs you");
  expect(card.textContent).toContain("asks Jane Founder");
  expect(card.textContent).toMatch(/held for 1h \d+m more/);
  expect(within(card).getByRole("button", { name: /Answer/ })).toBeTruthy();
  // AND IT IS NOT DRAWN AGAIN AS A BOX: one run, one row.
  expect(cardOf("In a box").textContent).toContain("Nothing is running in a box");
});

// A RUN PUT TO SOMEBODY ELSE IS NOT THE READER'S, whatever board it is on: it
// says whom it waits on, and offers the answer only where the engine says the
// reader may give it. The board drew every parked run as "Needs you" with an
// Answer, beside a Home that rightly listed none of them.
test("a parked run put to somebody else says whom it waits on, and answers only for who may", async () => {
  const parked = {
    turn_id: "t-theirs",
    agent_handle: "eng-search",
    role: "Engineer",
    status: "awaiting_clarification",
    question_waits: true,
    question: "Drop the polling fallback?",
    question_context: "",
    audience: "jane",
    audience_handles: ["jane"],
    started_at: ago(3_000_000),
    updated_at: ago(2_000_000),
    paused_at: ago(2_280_000),
    pause_ttl_seconds: 7_200,
    placement: "container",
    harness: "claude",
    box_exists: true,
    put_to: ["jane"],
    put_to_you: false,
    needs_you: false,
  };
  mount({ answers: { executors: { runs: [{ ...parked, may_answer: false }] } } });
  let card = cardOf("Waiting on a person");
  await within(card).findByText(/parked on a question/);
  expect(card.textContent).not.toContain("Needs you");
  expect(card.textContent).toContain("Waiting on Jane Founder");
  expect(within(card).queryByRole("button", { name: /Answer/ })).toBeNull();
  cleanup();

  mount({ answers: { executors: { runs: [{ ...parked, may_answer: true }] } } });
  card = cardOf("Waiting on a person");
  await within(card).findByText(/parked on a question/);
  expect(card.textContent).toContain("Waiting on Jane Founder");
  expect(card.textContent).toContain("you can answer");
  expect(within(card).getByRole("button", { name: /Answer/ })).toBeTruthy();
});

// THE STRIP IS THE ENGINE'S COUNT, summed into its cells exactly: a cell's
// value is the sum of the minute bars that start inside it.
test("the strip sums the engine's minute bars into its cells", () => {
  const now = Date.UTC(2026, 8, 28, 12, 0, 30);
  const bar = (min: number, count: number) => ({
    at: new Date(Date.UTC(2026, 8, 28, 11, min)).toISOString(),
    count,
  });
  // SIX-MINUTE CELLS, the width a six-hour window cuts into sixty.
  const cells = stripOf(
    {
      bucket: "minute",
      since: "",
      until: "",
      bars: [bar(54, 2), bar(55, 3), bar(59, 4)],
      total: 9,
      by_category: {},
    },
    now,
    6 * 60_000,
    60,
  );
  expect(cells.reduce((n, c) => n + c.v, 0)).toBe(9);
  // The 11:54 cell holds all three bars; the newest cell is 12:00, the one
  // the clock is in, and holds none.
  expect(cells.at(-2)).toEqual({ t: Date.UTC(2026, 8, 28, 11, 54), v: 9 });
  expect(cells.at(-1)).toEqual({ t: Date.UTC(2026, 8, 28, 12, 0), v: 0 });
});

// THE STRIP ASKS FOR ITS CELLS, AND ONCE A CELL. Asked at the window's own
// edges, which carry the clock's millisecond, the count was a new question at
// every tick: asked once a second where its poll says every thirty, with an
// answer slower than a second dropped for the next tick's. Its edges are its
// cells' own, the one in progress included, and move only as a cell turns.
//
// Mutation: ask at the window's unaligned edges, and every tick asks again.
test("the strip asks for its cells' edges, again only as a cell turns", async () => {
  vi.useFakeTimers({ now: Date.UTC(2026, 10, 30, 12, 0, 10) });
  try {
    const { asked } = mount();
    const edges = () =>
      asked.filter((q) => q.kind === "event_series").map((q) => [q.params.since, q.params.until]);
    await act(() => vi.advanceTimersByTimeAsync(0));
    const hour = ["2026-11-30T11:01:00.000Z", "2026-11-30T12:01:00.000Z"];
    expect(edges()).toEqual([hour]);
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    expect(edges(), "asked again as the clock ticked").toEqual([hour]);
    await act(() => vi.advanceTimersByTimeAsync(40_000));
    expect(edges().at(-1)).toEqual(["2026-11-30T11:02:00.000Z", "2026-11-30T12:02:00.000Z"]);
  } finally {
    vi.useRealTimers();
  }
});

// THE STRIP IS A SKELETON UNTIL ITS COUNT IS READ. Drawn from no answer, every
// cell at the baseline said nothing had happened in the window, a claim nobody
// had made; the count that lands draws it.
//
// Mutation: draw the strip whenever no refusal stands, and it is drawn empty
// while the count is still being read.
test("the strip is a skeleton, never an empty strip, until its count is read", async () => {
  let count: (series: unknown) => void = () => {};
  mount({
    answers: {
      event_series: () =>
        new Promise((resolve) => {
          count = resolve;
        }),
    },
  });
  const card = await waitFor(() => {
    const at = cardOf("Activity");
    expect(at.textContent).toContain("Counting the events");
    return at;
  });
  expect(within(card).queryByRole("img", { name: /buckets/ })).toBeNull();
  await act(async () => {
    count({
      bucket: "minute",
      since: ago(3_600_000),
      until: ago(0),
      bars: [],
      total: 0,
      by_category: {},
    });
  });
  expect(within(card).getByRole("img", { name: /buckets/ })).toBeTruthy();
  expect(card.textContent).not.toContain("Counting the events");
});

// A TURN ON NO ITEM SAYS WHAT WOKE IT. The row read "Search Engineer
// Executing" and stopped, which says the seat is busy and nothing about with
// what; the trigger rides every phase frame, so it is always there to say.
//
// Mutation: draw `stateLine` alone and the subject is gone.
test("a running turn on no item names what woke it after the verb", async () => {
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        turns: [{ turn_id: "t-free", started_at: ago(5_000), stage: "phase" }],
        live_calls: [
          {
            versions: ZERO_VERSIONS,
            turn_id: "t-free",
            phase: "execute",
            iteration: 1,
            trigger: { type: "meet_called", summary: "Drafting the 2.4 launch brief" },
            round_num: -1,
            rounds_used: 0,
            max_rounds: 24,
            in_progress: true,
            started_at: ago(5_000),
            updated_at: ago(1_000),
          },
        ],
      },
    ],
  });
  const row = liveRowOf(
    await within(cardOf("Running turns")).findByRole("link", { name: /Search Engineer/ }),
  );
  expect(row.textContent).toContain("Drafting the 2.4 launch brief");
  // AND THE ROUND IS ONE FROM THE OPENING FRAME, before the model answers.
  expect(row.textContent).toContain("round 1 of 24");
});

// WHAT WOKE A RUNNING TURN NAMES WHAT IT IS ABOUT, and each is a marked link
// to its page the reader may open, above the link that opens the turn.
test("a running turn's row links what its trigger names, and still opens its turn", async () => {
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        turns: [{ turn_id: "t-free", started_at: ago(5_000), stage: "phase" }],
        live_calls: [
          {
            versions: ZERO_VERSIONS,
            turn_id: "t-free",
            phase: "execute",
            iteration: 1,
            trigger: {
              type: "work_pickup",
              summary: `Search Engineer was ${NAMED_LINE}`,
              refs: NAMED_REFS,
            },
            round_num: -1,
            rounds_used: 0,
            max_rounds: 24,
            in_progress: true,
            started_at: ago(5_000),
            updated_at: ago(1_000),
          },
        ],
      },
    ],
    answers: { references: namedAnswer },
  });
  const link = await within(cardOf("Running turns")).findByRole("link", {
    name: /Search Engineer/,
  });
  const row = liveRowOf(link);
  await waitFor(() => expect(drawnRef(row, "ENG-287").tagName).toBe("A"));
  expectNamedLinks(row);
  expect(link.getAttribute("href")).toBe("#/live/turns/t-free");
  expect(row.querySelector("a a")).toBeNull();
});

// ONE WORKING COUNT, the shell's. The page drew its own "N working" beside the
// header's chip, the same number twice, and on a phone it pushed the chip off
// the page bar.
test("the page draws no working count of its own", async () => {
  mount({
    agents: [
      {
        agent_id: "a1",
        id: "a1",
        role: "Search Engineer",
        handle: "eng-search",
        activity: "working",
        turns: [{ turn_id: "t-1", started_at: ago(5_000), stage: "context" }],
      },
    ],
  });
  await screen.findByRole("heading", { name: "Running turns" });
  expect(screen.queryByText(/^\d+ working$|^Nobody working$/)).toBeNull();
});

// `failed=true`, THE SPELLING TURNS USES: an address carried between the two
// Live screens means the same thing on both, and `failed=1` meant nothing on
// Turns.
test("the failures chip writes and reads failed=true", async () => {
  mount({ hash: "#/live?failed=true" });
  const chip = await screen.findByRole("radio", { name: "failed phases" });
  expect(chip.getAttribute("aria-checked")).toBe("true");
  fireEvent.click(chip);
  await waitFor(() => expect(location.hash).not.toContain("failed="));
  fireEvent.click(chip);
  await waitFor(() => expect(location.hash).toContain("failed=true"));
});

// A COMPANY OF MORE AGENTS THAN AN ENUM MAY LIST keeps Ask Crewlet's
// Live filters: past the engine's bound the seat is declared by a handle's grammar,
// where an enum of every agent was a schema the frame left out of the page
// context, and the whole action with it. A seat the menu draws still parses,
// and one it does not is refused. Mutation: list every seat whatever their
// number, and the action is past the bound.
test("offers its filters to Ask Crewlet whatever the number of agents", () => {
  const seats = (n: number) =>
    Array.from({ length: n }, (_, i) => ({ handle: `agent-${i + 1}`, name: `Agent ${i + 1}` }));
  const now = () => Date.parse("2026-11-11T12:00:00Z");
  const most = urlArgs(liveFilterKeys(seats(ASSISTANT_ACTION_ARGS_MAX_ENUM), now));
  expect(most.properties?.seat?.enum).toHaveLength(ASSISTANT_ACTION_ARGS_MAX_ENUM);
  const keys = liveFilterKeys(seats(ASSISTANT_ACTION_ARGS_MAX_ENUM + 1), now);
  const args = urlArgs(keys);
  expect(actionArgsProblem(args)).toBeNull();
  expect(args.properties?.seat).toMatchObject({ pattern: SEAT_HANDLE, maxLength: MAX_LOGIN });
  expect(args.properties?.seat?.enum).toBeUndefined();
  expect(parseUrlPatch({ seat: `agent-${ASSISTANT_ACTION_ARGS_MAX_ENUM + 1}` }, keys).ok).toBe(
    true,
  );
  expect(parseUrlPatch({ seat: "nobody" }, keys).ok).toBe(false);
});

// A CARD'S TITLE IS ONE UNDER THE PAGE'S: the trail's last crumb is the h1,
// and every card here was a fixed h3, a level no heading on the page stood
// at. Mutation: put `as="h3"` back on a card's title and this goes red.
test("every card's title is a heading one under the page's title", async () => {
  const { asked } = mount();
  await phasesCard(asked);
  for (const title of [
    "Running turns",
    "Waiting on a person",
    "In a box",
    "Activity",
    "Recent phases",
  ]) {
    expect(screen.getByRole("heading", { name: title }).tagName, title).toBe("H2");
  }
});

// THE PHASE PICKER SAYS A PHASE IN THE RUNNING CARDS' WORDS, Context first. It
// listed the engine's ids ("execute", "review") beside cards that
// name the same phases "Context", "Execute" and "Review", and had no Context
// at all. The picker and Ask Crewlet's filter read the one option list.
//
// Mutation: label the options with the ids again, or drop "context".
test("the phase picker names each phase in the running cards' words, Context first", () => {
  const phase = liveFilterKeys([], () => 0).phase!;
  const values = phase.values ?? [];
  expect(values).toEqual(["context", "execute", "review"]);
  expect(values.map((v) => phase.words!(v))).toEqual(["Context", "Execute", "Review"]);
});
