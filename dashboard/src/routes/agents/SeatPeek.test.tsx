/**
 * The seat peek: what it reads, what it withholds, and what it lets a reader
 * do — without a refused request and within three questions, plus one read of
 * the identity directory for a human seat and a reader it answers.
 */

import { NO_MANAGER } from "~/lib/seats.ts";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { SeatPeek, budgetLine, turnOrdinal } from "./SeatPeek.tsx";
import { PERIOD_WORDS } from "~/lib/budget.ts";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { RunsBoardProvider } from "~/lib/runs.ts";
import { OWN_SEAT_MESSAGE, WRITE_REASONS } from "~/lib/useWriteAccess.ts";
import { CHART_ORG } from "~/test/orgchart.ts";
import {
  LiveSocket,
  Store,
  type AgentRow,
  type ExecutorEntry,
  type OrgProjection,
} from "~/protocol/index.ts";
import type { BudgetWindow } from "~/protocol/types.ts";
import type { EngineHealth } from "~/contract/health.ts";
import { healthFrame } from "~/test/health.ts";
import { ZERO_VERSIONS } from "~/test/liveCall.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { installWindow } from "~/testing.tsx";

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
  location.hash = "#/company/org?peek=seat%3Aswe";
});

afterEach(() => {
  cleanup();
  location.hash = "";
  vi.unstubAllGlobals();
});

/**
 * The identity directory answering `GET /iam/seats` with jane's seat as each
 * case wants it — held, invited or vacant — and every request recorded.
 */
function directory(jane: Record<string, unknown>) {
  const paths: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      paths.push(path);
      return new Response(
        JSON.stringify(
          path === "/iam/seats"
            ? { seats: [{ handle: "jane", name: "Jane Founder", ...jane }] }
            : { error: "no_route" },
        ),
        {
          status: path === "/iam/seats" ? 200 : 404,
          headers: { "Content-Type": "application/json" },
        },
      );
    }),
  );
  return paths;
}

const HELD = {
  holder: { person: "p-jane", kind: "person", login: "jane.doe", stage: "suspended" },
};
const INVITED = {
  invitation: { id: "inv-3", email: "jane@example.com", expires_at: "2031-05-08T09:00:00Z" },
};
const VACANT = {};

const window_ = (period: BudgetWindow["period"], used: number, limit: number): BudgetWindow => ({
  period,
  window: period === "day" ? "2031-05-01" : period === "week" ? "2031-W18" : "2031-05",
  starts_at: "2031-05-01T00:00:00Z",
  resets_at: "2031-05-02T00:00:00Z",
  used,
  limit,
  state: "ok",
});

/** SWE, working ENG-412 on its seventh round of twenty-five, with a model
 *  chain and three tool sources on the public projection. */
function org(): OrgProjection {
  const copy = structuredClone(CHART_ORG) as OrgProjection & {
    units: { children?: { roles?: Record<string, unknown>[] }[] }[];
  };
  const swe = copy.units[1]!.children![0]!.roles![0]!;
  swe.goal = "Keep the scheduler reliable.";
  swe.llm = { execute: ["anthropic-main", "backup"] };
  swe.tool_sources = ["builtin", "mcp:gitlab", "mcp:slack", "mcp:sentry"];
  return copy;
}

const SWE: AgentRow = {
  agent_id: "a-swe",
  id: "swe",
  role: "SWE",
  handle: "swe",
  activity: "working",
  turns: [
    {
      turn_id: "turn-2",
      started_at: "2031-05-01T08:00:00Z",
      stage: "running",
      work_item: { backend: "native", id: "t-412", key: "ENG-412", project: "ENG" },
    },
  ],
  live_calls: [
    {
      versions: ZERO_VERSIONS,
      turn_id: "turn-2",
      phase: "execute",
      model: "claude-sonnet-5",
      // THE ENGINE'S TWO COUNTERS: the round in flight, zero-based, and the
      // rounds that have come back, one-based — the seventh round is running.
      round_num: 6,
      rounds_used: 6,
      max_rounds: 25,
      work_item: { backend: "native", id: "t-412", key: "ENG-412", project: "ENG" },
      in_progress: true,
      updated_at: "2031-05-01T08:06:00Z",
    },
  ],
  budget: { windows: [window_("day", 630_000, 1_000_000), window_("month", 2_000_000, 9_000_000)] },
} as unknown as AgentRow;

async function mount(
  viewer: Record<string, unknown>,
  {
    projection = org(),
    agents = [SWE],
    executors = [],
    durable = [],
    handle = "swe",
    health = healthFrame(),
  }: {
    projection?: OrgProjection;
    agents?: AgentRow[];
    executors?: ExecutorEntry[];
    /** The engine's durable rows (`executors`), with what it says of each for the reader. */
    durable?: Record<string, unknown>[];
    handle?: string;
    health?: EngineHealth;
  } = {},
) {
  const store = new Store();
  store.applyHealth(health);
  store.applyOrg(projection);
  store.applySeats(agents);
  if (executors.length) store.applyExecutors(executors);
  const socket = new LiveSocket(store);
  const asked: string[] = [];
  const params: Record<string, unknown[]> = {};
  (socket as unknown as { query: (what: string, p?: unknown) => Promise<unknown> }).query = (
    what,
    p,
  ) => {
    asked.push(what);
    (params[what] ??= []).push(p);
    if (what === "viewer") return Promise.resolve(viewer);
    if (what === "fleet") {
      return Promise.resolve({
        nodes: [],
        seats: [{ handle: "swe", node: "node-2", acquired_at: "2031-05-01T08:02:00Z" }],
        duties: [],
      });
    }
    if (what === "work_workload") {
      return Promise.resolve({
        rows: [
          {
            handle: "swe",
            open: 4,
            blocked: 1,
            overdue: 0,
            flow: { working: 1, blocked: 0, waiting: 1, held: 0, due: 0, stuck: 1, moving: 0 },
            load: 2,
          },
        ],
        flow_live: true,
      });
    }
    if (what === "executors") return Promise.resolve({ runs: durable });
    if (what === "work_item_turns") {
      return Promise.resolve({
        item: "t-412",
        key: "ENG-412",
        turns: [{ turn_id: "turn-1", ordinal: 1 }],
      });
    }
    return Promise.reject(new Error(`the peek asked for ${what}`));
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <RunsBoardProvider>
          <Router>
            <SeatPeek handle={handle} />
          </Router>
        </RunsBoardProvider>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
  // THE FRAME'S READS ARE NOT THE PEEK'S: who the reader is, and every run.
  return { asked: asked.filter((w) => w !== "viewer" && w !== "executors"), params };
}

const ANONYMOUS = { login: "", owner: "", acts: [] };
const OPERATOR = {
  login: "ops",
  grants: ["admin", "worklet", "doclet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  acts: ["create_work_item"],
};

// AN ANONYMOUS READER IS TOLD WHAT THE PUBLIC PUSH SAYS, AND ASKED FOR
// NOTHING IT WOULD BE REFUSED. `fleet` is operator-only; a read sent anyway
// would come back refused and draw a refusal where a sentence belongs. But
// `/health` is public, so the node's own name and the seats it holds are
// already on this reader's screen — and the profile's Setup card says them.
// The peek said "Shown to operators" over the same fact.
test("an anonymous reader sees what the health push says of the node, and sends no guarded read", async () => {
  const { asked } = await mount(ANONYMOUS, {
    health: healthFrame({ node: "node-1", seats: ["swe"] }),
  });
  // IN WORDS ON THE ROW, where a sighted reader reads them.
  const running = screen.getByText("Running on").nextElementSibling;
  expect(running?.textContent).toBe("this node · node-1");
  expect(asked).not.toContain("fleet");
  expect(asked).not.toContain("config");
  // THE CHAIN IS PUBLIC, so it is drawn for everybody.
  expect(screen.getByText("anthropic-main")).toBeTruthy();
});

// NEVER WHICH PEER: that is the fleet read's, and the push does not say it.
test("an anonymous reader is told a seat another node holds is another node's", async () => {
  await mount(ANONYMOUS, { health: healthFrame({ node: "node-1", seats: ["cto"] }) });
  expect(screen.getByText("Running on").nextElementSibling?.textContent).toBe("another node");
});

test("an operator sees the node that holds the seat and since when", async () => {
  const { asked } = await mount(OPERATOR);
  expect(asked).toContain("fleet");
  expect(screen.getByText(/node-2/)).toBeTruthy();
});

// A SEAT'S OPEN WORK SAYS WHAT WANTS IT NOW (ADR-0162): its load, then what
// waits or sticks, so a desk of parked work does not read as a busy one.
test("a seat's open work names its load and what keeps the rest from moving", async () => {
  await mount(OPERATOR);
  expect(
    screen.getByText("4 tasks · 2 to move now · 1 waiting · 1 stuck · 1 blocked"),
  ).toBeTruthy();
});

// AT MOST THREE READS PER OPEN, in the heaviest case: an operator, a seat
// working on a task.
test("the peek asks at most three questions", async () => {
  const { asked } = await mount(OPERATOR);
  expect(new Set(asked).size).toBeLessThanOrEqual(3);
  expect(asked).not.toContain("config");
});

// A HUMAN SEAT SAYS WHAT HOLDS IT, for every signed-in reader, and is asked
// ONE more read — the directory, which the engine masks per reader — never for
// an agent's seat, whose holder is the engine. The CONTROLS: the operator's
// agent-seat peek above asks no directory at all, and a browser nobody signed
// in on is asked nothing and shown no fact. Mutation: read the directory for
// every seat, or for an anonymous reader, and a count here goes red.
//
// THE VALUE DOES NOT REPEAT ITS TERM: the card's line begins "Held by", and
// drawn under the term it read "Held by / Held by jane.doe (suspended)".
test.each([
  ["held", HELD, "jane.doe (suspended)"],
  [
    "service account's",
    { holder: { person: "m-ci", kind: "machine", login: "ci:release", stage: "active" } },
    "The service account ci:release",
  ],
  ["invited", INVITED, "An open invitation · jane@example.com"],
  ["vacant", VACANT, "Nobody yet"],
])("a %s human seat's peek says what holds it, in one directory read", async (_, jane, line) => {
  const paths = directory(jane);
  const { asked } = await mount(OPERATOR, { handle: "jane" });
  expect(screen.getByText("Held by").nextElementSibling?.textContent).toBe(line);
  expect(paths.filter((p) => p === "/iam/seats")).toHaveLength(1);
  expect(new Set(asked).size).toBeLessThanOrEqual(3);
});

test("an agent's seat and an anonymous reader ask it nothing, and every signed-in reader asks once", async () => {
  const paths = directory(VACANT);
  await mount(OPERATOR);
  expect(paths).toEqual([]);
  expect(screen.queryByText("Held by")).toBeNull();
  cleanup();
  const anonymous = directory(VACANT);
  await mount(ANONYMOUS, { handle: "jane" });
  expect(anonymous).toEqual([]);
  expect(screen.queryByText("Held by")).toBeNull();
  cleanup();
  const tracker = directory(VACANT);
  await mount({ ...OPERATOR, grants: ["worklet"] }, { handle: "jane" });
  expect(tracker.filter((p) => p === "/iam/seats")).toHaveLength(1);
  expect(screen.getByText("Held by").nextElementSibling?.textContent).toBe("Nobody yet");
});

// THE PEEK FILLS A SEAT TOO — on a phone it is where those gestures are —
// for Admin alone: a reader without it reads the fact with no control. A
// vacant seat offers Invite and Create, an invited one its cancellation, a
// held one nothing. Mutation: drop the grant check and that reader is
// offered both.
test("a vacant human seat's peek offers Invite and Create to an administrator alone", async () => {
  directory(VACANT);
  await mount(OPERATOR, { handle: "jane" });
  const foot = screen.getByRole("button", { name: "Invite" }).closest("footer") as HTMLElement;
  expect(within(foot).getByRole("button", { name: "Add person" })).toBeTruthy();
  fireEvent.click(within(foot).getByRole("button", { name: "Add person" }));
  expect(screen.getByRole("dialog", { name: "Add someone as Jane Founder" })).toBeTruthy();
  cleanup();

  directory(VACANT);
  await mount({ ...OPERATOR, grants: ["worklet", "doclet"] }, { handle: "jane" });
  expect(screen.getByText("Held by").nextElementSibling?.textContent).toBe("Nobody yet");
  expect(screen.queryByRole("button", { name: "Invite" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Add person" })).toBeNull();
  cleanup();

  directory(INVITED);
  await mount(OPERATOR, { handle: "jane" });
  expect(screen.getByRole("button", { name: "Cancel invitation" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Invite" })).toBeNull();
  cleanup();

  directory(HELD);
  await mount(OPERATOR, { handle: "jane" });
  for (const name of ["Invite", "Add person", "Cancel invitation"]) {
    expect(screen.queryByRole("button", { name })).toBeNull();
  }
});

// THE STATE CARD: the engine's line, and which turn on the task and which
// round of how many.
test("the state card names the turn on the task and the round", async () => {
  const { params } = await mount(OPERATOR);
  expect(screen.getByText(/Executing ENG-412/)).toBeTruthy();
  expect(screen.getByText("Turn 2 · round 7 of 25")).toBeTruthy();
  // ASKED FOR BY THE TASK'S ID, shown by its key: a key another task claimed
  // first would number this turn on the claimant's list.
  expect(params["work_item_turns"]).toEqual([{ id: "t-412", limit: 1 }]);
  expect(screen.getByText(/serving now: claude-sonnet-5/)).toBeTruthy();
});

// ANOTHER TRACKER'S ITEM HAS NO TURNS TO COUNT: asked by its key, Worklet would
// number the turn on a task of its own. Mutation: ask by the key, and this fails.
test("the state card counts no turns on another tracker's item", async () => {
  const swe = structuredClone(SWE);
  const ref = { backend: "desk", id: "10042", key: "ENG-412", project: "ENG" };
  swe.turns![0]!.work_item = ref;
  swe.live_calls![0]!.work_item = ref;
  const { params } = await mount(OPERATOR, { agents: [swe] });
  expect(screen.getByText(/Executing ENG-412/)).toBeTruthy();
  expect(screen.getByText("round 7 of 25")).toBeTruthy();
  expect(params["work_item_turns"]).toBeUndefined();
});

// THE CHART TO THE TURN IN TWO PRESSES: the card opens this peek, and its state
// card watches the running turn — its Transcript, the phase it is on open. A
// seat that is not working has no such link, and neither has one whose turn
// has published no id yet.
test("the state card watches the running turn, and only a running one", async () => {
  await mount(OPERATOR);
  const state = screen.getByRole("region", { name: "Doing now" });
  expect(within(state).getByRole("link", { name: "Watch live" }).getAttribute("href")).toBe(
    "#/live/turns/turn-2?tab=transcript",
  );
  cleanup();
  await mount(OPERATOR, {
    agents: [{ ...SWE, activity: "idle", turns: [], live_calls: [] } as AgentRow],
  });
  expect(screen.queryByRole("link", { name: "Watch live" })).toBeNull();
  cleanup();
  await mount(OPERATOR, { agents: [{ ...SWE, turns: [], live_calls: [] } as AgentRow] });
  expect(screen.queryByRole("link", { name: "Watch live" })).toBeNull();
});

// ONE TURN'S LINE, CLOCK AND LINK: a run that can't be closed leaves its parked turn first on
// the row, and the seat is at work on the other, or on one that the row doesn't name. The run has
// a link of its own. Mutations: read the row's first turn as it is; leave that link out.
test("the state card reads the turn at work beside a run that can't be closed", async () => {
  const swe = structuredClone(SWE);
  swe.turns = [
    { turn_id: "turn-1", started_at: "2030-05-01T08:00:00Z", stage: "parked" },
    ...swe.turns!,
  ];
  swe.ending = { turn_id: "turn-1", at: "2030-05-01T09:00:00Z", stuck: true, holds_inbox: false };
  await mount(OPERATOR, { agents: [swe] });
  const state = screen.getByRole("region", { name: "Doing now" });
  expect(within(state).getByText(/Executing ENG-412/).textContent).not.toMatch(/turns|\d{3,}h/);
  expect(within(state).getByRole("link", { name: "Watch live" }).getAttribute("href")).toBe(
    "#/live/turns/turn-2?tab=transcript",
  );
  const open = { name: "Open the run that isn't closed" };
  expect(within(state).getByRole("link", open).getAttribute("href")).toBe(
    "#/live/executors/turn-1",
  );
  cleanup();
  await mount(OPERATOR, { agents: [{ ...swe, turns: swe.turns!.slice(0, 1), live_calls: [] }] });
  const alone = screen.getByRole("region", { name: "Doing now" });
  expect(alone.textContent).not.toMatch(/\d{3,}h/);
  expect(within(alone).queryByRole("link", { name: "Watch live" })).toBeNull();
  expect(within(alone).getByRole("link", open)).toBeTruthy();
});

// A BUDGET IS LABELLED BY ITS OWN WINDOW, never by a period the screen
// assumed: a month's ceiling under "Budget today" is a different claim.
test("each capped window is labelled with its own period", async () => {
  await mount(ANONYMOUS);
  expect(screen.getByText("Budget today")).toBeTruthy();
  expect(screen.getByText("Budget this month")).toBeTruthy();
  expect(screen.queryByText("Budget this week")).toBeNull();
  for (const period of ["day", "week", "month"] as const) {
    expect(budgetLine(window_(period, 1, 2)).label).toBe(`Budget ${PERIOD_WORDS[period]}`);
  }
});

test("a seat nothing caps says so", async () => {
  await mount(ANONYMOUS, { agents: [{ ...SWE, budget: null } as AgentRow] });
  expect(screen.getByText("No budget")).toBeTruthy();
});

// THE COMPANY'S CEILINGS BIND EVERY SEAT: a seat with none of its own under a
// company that caps a window is not one "nothing caps".
test("a seat with no budget of its own under a capped company names the company's ceiling", async () => {
  const projection = org();
  projection.token_budget = { day: 60_000_000 };
  await mount(ANONYMOUS, { projection, agents: [{ ...SWE, budget: null } as AgentRow] });
  expect(screen.getByText("No seat budget; the company's 60M/day applies")).toBeTruthy();
  expect(screen.queryByText("No budget")).toBeNull();
});

// MESSAGE IS NEVER HIDDEN: it is held with the reason for every reader who
// cannot act, and pressable for one who can.
test.each([
  ["anonymous", ANONYMOUS, WRITE_REASONS.anonymous],
  ["not served", { ...OPERATOR, acts: [] }, WRITE_REASONS.not_served],
])("Message is held with the reason for a reader who is %s", async (_, viewer, reason) => {
  await mount(viewer);
  const message = screen.getByRole("button", { name: /Message/ });
  expect(message.getAttribute("aria-disabled")).toBe("true");
  expect(message.getAttribute("title")).toBe(reason);
});

// THE COMPANY RUNS CHATLET until the engine says otherwise, and an admin holds
// it, so Message is the conversation and pressable where the engine opens one.
test("Message is pressable for a reader who can write to the seat", async () => {
  await mount({ ...OPERATOR, acts: ["create_work_item", "open_dm"] });
  const message = screen.getByRole("button", { name: /Message/ });
  expect(message.getAttribute("aria-disabled")).not.toBe("true");
});

// YOUR OWN SEAT, PEEKED FROM THE CHART, IS THE PAGE'S OWN SEAT: Message held —
// an ask of it is a question only you could answer — and the way to your
// Account, which the page carried and the peek did not, so a person who found
// themselves on the chart offered to message themselves and found no way to
// their own security. The CONTROL is a colleague's seat by the same reader:
// Message free and no Account. Mutation: drop the button's own-seat rule and
// the first half goes red; draw the card on every seat and the second does.
test("your own seat's peek holds Message and points to your Account, and a colleague's does not", async () => {
  const jane = {
    login: "jane.doe",
    grants: ["worklet"],
    handle: "jane",
    owner: "jane",
    acts: ["create_work_item"],
  };
  await mount(jane, { handle: "jane" });
  const foot = document.querySelector(".seat-peek-foot")!;
  const message = within(foot as HTMLElement).getByRole("button", { name: "Message" });
  expect(message.getAttribute("aria-disabled")).toBe("true");
  expect(message.getAttribute("title")).toBe(OWN_SEAT_MESSAGE);
  const card = screen.getByRole("heading", { name: "Your account" }).closest(".prof-card")!;
  expect(
    within(card as HTMLElement)
      .getByRole("link", { name: "Account" })
      .getAttribute("href"),
  ).toBe("#/account");
  cleanup();

  await mount(jane, { handle: "swe" });
  expect(screen.getByRole("button", { name: "Message" }).getAttribute("aria-disabled")).not.toBe(
    "true",
  );
  expect(screen.queryByRole("heading", { name: "Your account" })).toBeNull();
  expect(document.querySelector('a[href="#/account"]')).toBeNull();
});

// THE FOOTER KEEPS ONE ROW: Message and Assign task, with Ask as a task in
// its "More" where Message is the conversation, as on the seat page. A third
// button beside Message pushed Assign task onto a row of its own. Mutation:
// draw the ask as a button in the footer.
test("the footer holds Message and Assign task, and Ask as a task in its More", async () => {
  const ada = {
    login: "ada.lovelace",
    grants: ["worklet", "chatlet"],
    handle: "ada",
    owner: "ada",
    acts: ["create_work_item", "update_work_item", "open_dm"],
  };
  await mount(ada, {
    projection: {
      ...org(),
      services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
    } as OrgProjection,
  });
  const foot = document.querySelector<HTMLElement>(".seat-peek-foot")!;
  expect(within(foot).queryByRole("button", { name: /Ask as a task/ })).toBeNull();
  fireEvent.click(within(foot).getByRole("button", { name: "More on SWE" }));
  expect(screen.getByRole("menuitem", { name: /Ask as a task/ })).toBeDefined();
});

// ONE WAY TO THE PROFILE, the rail's own Open, at every width: the footer's
// primary was "Open profile", a second navigation to the page the rail's bar
// already opens, ahead of the seat's own actions. Message leads the footer
// instead. Mutation: draw Open profile in the footer, or Message secondary.
test("the footer leads with Message and offers no second way to the profile", async () => {
  for (const width of [1440, 390]) {
    const shown = installWindow(width);
    try {
      await mount({
        login: "ada.lovelace",
        grants: ["worklet"],
        handle: "ada",
        owner: "ada",
        acts: ["create_work_item", "update_work_item"],
      });
      const foot = document.querySelector<HTMLElement>(".seat-peek-foot")!;
      expect(within(foot).queryByRole("link"), `${width}`).toBeNull();
      const message = within(foot).getByRole("button", { name: "Message" });
      expect(message.className, `${width}`).toContain("primary");
    } finally {
      shown.restore();
      cleanup();
    }
  }
});

// A SEAT THE ENGINE GAVE NO MANAGER says so rather than leaving the line
// blank, in the Table's own words for it: the panel said "Nobody, top of the
// chart" beside a row reading "No manager". Mutation: give the panel words
// of its own.
test("a seat with no manager says so in the Table's words", async () => {
  await mount(ANONYMOUS, { handle: "jane" });
  expect(screen.getByText(NO_MANAGER)).toBeTruthy();
});

// A WORKING SEAT'S PANEL NAMES ITS STATE AS ITS ROW DOES, "Working", before
// what it is doing, and says the phase once: it read "Executing" where the
// row read "Working", then "executing" again in the turn's facts. Mutation:
// drop the word, or say the parked phase in the facts.
test("a working seat's panel leads with the row's word and says its phase once", async () => {
  await mount(ANONYMOUS, {
    agents: [{ ...SWE, turns: [{ ...SWE.turns![0]!, stage: "parked" }] }],
  });
  const line = document.querySelector(".seat-peek-line")!.textContent ?? "";
  expect(line.startsWith("Working · ")).toBe(true);
  const state = document.querySelector(".seat-peek-state")!.textContent ?? "";
  expect(state.toLowerCase().split("executing")).toHaveLength(2);
});

// AND THE WORD ONCE: a turn whose phase names nothing reads "Working on
// ENG-412" in the engine's own line, and the word before it made "Working ·
// Working on ENG-412". Mutation: prefix the word whatever the line begins with.
test("a working seat's panel says its word once where the line already begins with it", async () => {
  await mount(ANONYMOUS, {
    agents: [{ ...SWE, live_calls: [], current_phase: "" } as unknown as AgentRow],
  });
  const line = document.querySelector(".seat-peek-line")!.textContent ?? "";
  expect(line.startsWith("Working on ENG-412")).toBe(true);
  expect(line.split("Working")).toHaveLength(2);
});

test("the tools name their source, and one past three is drawn rather than counted", async () => {
  await mount(ANONYMOUS);
  expect(screen.getByText("Built-in")).toBeTruthy();
  expect(screen.getByText("gitlab")).toBeTruthy();
  expect(screen.getByText("sentry")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /more tool/ })).toBeNull();
});

// WHICH TURN THIS IS: the running turn is written when it ends, so it is the
// one after the newest recorded — unless a segment of it is already recorded.
test("the turn ordinal follows the task's own turn list", () => {
  expect(turnOrdinal("t3", { turn_id: "t2", ordinal: 2 }, true)).toBe(3);
  expect(turnOrdinal("t2", { turn_id: "t2", ordinal: 2 }, true)).toBe(2);
  expect(turnOrdinal("t1", undefined, true)).toBe(1);
  expect(turnOrdinal("t1", undefined, false)).toBeNull();
});

/** SWE's executor, parked on a person, with `over` laid on top. */
function parked(over: Partial<ExecutorEntry> = {}): ExecutorEntry {
  return {
    turn_id: "turn-2",
    role: "SWE",
    agent_handle: "swe",
    agent_id: "a-swe",
    harness: "claude-code",
    sandbox_id: "sb-1",
    status: "awaiting_clarification",
    question_waits: true,
    started_at: "2031-05-01T08:00:00Z",
    question: "Drop the fallback?",
    question_context: "",
    ...over,
  };
}

// A RUN PARKED ON A PERSON IS ANSWERED FROM THE PANEL, beside what it asks: an
// open question with the run's Answer, and a call it holds for approval with
// the approval's own three answers, never Answer, which the engine refuses
// for a held call. Mutation: draw Answer for a held call and the second half
// fails.
/** A parked run's durable row, as the engine answers it for a reader who may or may not answer it. */
function durableOf(entry: ExecutorEntry, mayAnswer: boolean): Record<string, unknown> {
  return {
    ...entry,
    question_context: entry.question_context ?? "",
    audience_handles: ["cto"],
    put_to: ["cto"],
    put_to_you: false,
    may_answer: mayAnswer,
    needs_you: false,
    placement: "",
    paused_at: "",
    pause_ttl_seconds: 0,
    updated_at: entry.started_at,
    answerable_in_chat: false,
  };
}

test("an executor's question carries Answer, and a held call Allow once, Always allow and Deny", async () => {
  const reader = { ...OPERATOR, acts: ["create_work_item", "answer_executor"] };
  await mount(reader, { executors: [parked()], durable: [durableOf(parked(), true)] });
  const question = (await screen.findByText(/executor is waiting on a question/)).closest(
    ".crewlet-callout",
  ) as HTMLElement;
  expect(question.textContent).toContain("Drop the fallback?");
  expect(within(question).getByRole("button", { name: "Answer" })).toBeTruthy();
  expect(within(question).queryByRole("button", { name: "Allow once" })).toBeNull();
  cleanup();

  const heldEntry = parked({
    held_call: {
      id: "held-1",
      server: "gitlab",
      tool: "gitlab.merge",
      raw: "merge",
      digest: "sha256:0f",
      held_at: "2031-05-01T08:05:00Z",
      act: "other",
      delegation: null,
    },
  });
  await mount(reader, { executors: [heldEntry], durable: [durableOf(heldEntry, true)] });
  const held = (await screen.findByText(/executor asks to call/)).closest(
    ".crewlet-callout",
  ) as HTMLElement;
  expect(held.textContent).toContain("gitlab.merge");
  for (const name of ["Allow once", "Always allow", "Deny"]) {
    expect(within(held).getByRole("button", { name }), name).toBeTruthy();
  }
  expect(within(held).queryByRole("button", { name: "Answer" })).toBeNull();
  // AND NOWHERE ELSE IN THE PANEL: the controls draw no second answer.
  expect(screen.queryByRole("button", { name: "Answer" })).toBeNull();
});

// A READER THE ENGINE SAYS MAY NOT ANSWER is offered no answer, and told whom
// the run waits on: whether a reader may answer is the engine's to say on the
// run's row (`may_answer`, the answer route's own authority), never a rule
// the peek keeps. Mutation: draw the answer whatever `may_answer` says, and
// the buttons come back.
test("a reader the engine says may not answer is offered no answer, and told whom it waits on", async () => {
  const reader = { login: "fe.dev", grants: ["worklet"], handle: "fe", owner: "fe", acts: [] };
  await mount(reader, { executors: [parked()], durable: [durableOf(parked(), false)] });
  const question = (await screen.findByText(/executor is waiting on a question/)).closest(
    ".crewlet-callout",
  ) as HTMLElement;
  expect(question.textContent).toMatch(/Waiting on /);
  expect(within(question).queryByRole("button", { name: "Answer" })).toBeNull();
  cleanup();

  const heldEntry = parked({
    held_call: {
      id: "held-1",
      server: "gitlab",
      tool: "gitlab.merge",
      raw: "merge",
      digest: "sha256:0f",
      held_at: "2031-05-01T08:05:00Z",
      act: "other",
      delegation: null,
    },
  });
  await mount(reader, { executors: [heldEntry], durable: [durableOf(heldEntry, false)] });
  const held = (await screen.findByText(/executor asks to call/)).closest(
    ".crewlet-callout",
  ) as HTMLElement;
  for (const name of ["Allow once", "Always allow", "Deny"]) {
    expect(within(held).queryByRole("button", { name }), name).toBeNull();
  }
});

// THE SEAT'S RUN IS THE ONE EVERY SCREEN FOLDS (`lib/runs.ts`): the durable
// row wins over a push that has not caught up. A peek that read the push
// alone still said the executor asked to call a tool, with the answer beside
// it, after the call was answered, while Live, reading the durable row, said
// nobody was waiting. Mutation: draw the peek off the push alone, and the
// answered run's question comes back.
test("a run the engine has recorded answered is not drawn as waiting from a push behind it", async () => {
  const reader = { ...OPERATOR, acts: ["create_work_item", "answer_executor"] };
  await mount(reader, {
    executors: [parked()],
    durable: [{ ...durableOf(parked(), true), status: "answered", question_waits: false }],
  });
  await afterMicrotasks();
  await afterMicrotasks();
  expect(screen.queryByText(/executor is waiting on a question/)).toBeNull();
  expect(screen.queryByRole("button", { name: "Answer" })).toBeNull();
});
