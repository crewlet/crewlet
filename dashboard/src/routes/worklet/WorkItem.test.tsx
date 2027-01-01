/**
 * One task, whole: what its page and its peek CLAIM, and the changes a person
 * makes on it as themselves.
 *
 * The rail is where a task's stored values meet the words a person uses for
 * them, and every case there is a value whose raw form is meaningless on
 * screen: an option's uuid under a field heading, a dependency labelled from
 * the wrong end, a zero where nobody wrote anything, a team's key where its
 * name belongs. The page is where the task's three histories meet: a turn card
 * that must say what the turn did and what the reviewer asked for, a thread
 * past its first page, and the one turn running on THIS task now.
 */

import {
  applyPageAction,
  pageSnapshot,
  resetPageContextForTest,
  setFramePage,
} from "~/app/assistant/context.ts";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { useState, type ReactNode } from "react";
import { EMPTY_VALUE, LayerHost, ToastProvider } from "@crewlethq/ui";

import { ItemPeek, RemovedNote, WorkItem as WorkItemPage, itemFlags, liveOn } from "./WorkItem.tsx";
import { Subtasks } from "./item/Body.tsx";
import { ItemRail, Relations, linkHeading, standingWords } from "./item/Rail.tsx";
import { Routing, TurnCard, changeSentence, turnPills } from "./item/Activity.tsx";
import { Router, href } from "~/app/router.tsx";
import { pathOf, refToken } from "~/app/frame/objects.ts";
import { PeekHost, PeekNeighbours } from "~/app/frame/PeekHost.tsx";
import { loadChunk } from "~/app/lazyScreen.ts";
import { FrameReadings } from "~/app/Shell.tsx";
import { turnOf } from "~/lib/seatturn.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { WRITE_REASONS } from "~/lib/useWriteAccess.ts";
import { reloadForTest } from "~/lib/prefs.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
import { session } from "~/protocol/session.ts";
import type {
  WorkActivityRecord,
  WorkItem,
  WorkItemDetail,
  WorkItemTurn,
  WorkProjectDetail,
  WorkRoutingAnswer,
} from "~/protocol/index.ts";
import { DECISION_OPTION_MAX_BYTES, DECISION_QUESTION_MAX_BYTES } from "~/contract/work.ts";
import { entriesAnswer, namedAnswer, summary, type AtlasFixture } from "~/test/atlas.ts";
import { healthFrame } from "~/test/health.ts";
import { withDerived } from "~/test/org.ts";
import { ZERO_VERSIONS } from "~/test/liveCall.ts";
import { DUPLICATE, DUPLICATE_TITLE, SHARED_KEY, collidingHits } from "~/test/keyCollision.ts";
import { pick } from "~/testing.tsx";
import { settled } from "~/test/settle.ts";
import { ENGINE_HEADERS, engineJson } from "~/test/engineAnswer.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

const NOW = Date.parse("2031-04-16T12:00:00Z");

const EVERY_TOOL = [
  "update_work_item",
  "comment_on_work_item",
  "create_work_item",
  "restore_work_item",
  "write_page",
];

const JANE = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet", "doclet"],
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
  acts: EVERY_TOOL,
};

const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Ada Okonkwo", handle: "ada", kind: "agent" },
    { name: "SWE", handle: "swe", kind: "agent" },
  ],
  units: [],
};

const task = (over: Partial<WorkItem> = {}): WorkItem => ({
  id: "t-1",
  key: "ENG-42",
  project: "ENG",
  title: "Fix the login race",
  status: "in_progress",
  version: 7,
  ...over,
});

const detail = (over: Partial<WorkItemDetail> = {}): WorkItemDetail => ({
  flow: null,
  flow_live: false,
  task: task(),
  reassignment_budget: 8,
  entries_withheld: 0,
  complete: true,
  ...over,
});

/** ENG-42 as the engine reads it while swe's turn is on it (ADR-0162). */
const WORKED = detail({
  task: task({ assignee: "swe" }),
  flow: { state: "working", cause: "turn", since: null, until: null, reason: "" },
  flow_live: true,
});

const project = (over: Partial<WorkProjectDetail> = {}): WorkProjectDetail => ({
  stuck_after_hours: 8,
  stuck_after_hours_set: false,
  key: "ENG",
  name: "Engineering",
  unit: { resolved: true },
  lead: {},
  task_counts: { todo: 1, active: 0, done: 0, closed: 0 },
  version: 1,
  statuses: [],
  types: [],
  tags: [
    { slug: "bug", label: "bug" },
    { slug: "provisioner", label: "provisioner" },
  ],
  fields: [
    {
      fields: [
        {
          id: "f-sev",
          slug: "severity",
          name: "Severity",
          type: "dropdown",
          config: { options: [{ id: "o-1", slug: "high", name: "High" }] },
        },
      ],
    },
  ],
  policy_stamp: 1,
  complete: true,
  ...over,
});

const turn = (over: Partial<WorkItemTurn> = {}): WorkItemTurn => ({
  turn_id: "run-1",
  ordinal: 1,
  seat: "swe",
  segments: 1,
  tokens: 38_400,
  cache_read: 0,
  rounds: 7,
  wall_ms: 842_000,
  outcome: "done",
  phases: ["execute", "review"],
  at: "2031-04-15T16:40:00Z",
  ...over,
});

type Answer = unknown | ((params: Record<string, unknown>) => Promise<unknown>);

const QUIET: Record<string, Answer> = {
  // THE SHELL'S OWN READS — the inbox count the frame keeps.
  inbox: { handle: "jane", notices: [], primary_reasons: [], unread: 0, primary: 0 },
  decisions: { handle: "jane", items: [], total: 0, capped: false },
  work_item: detail(),
  work_project: project(),
  work_items: { items: [], complete: true },
  work_activity: { records: [], complete: true },
  work_comments: { item: "t-1", key: "ENG-42", title: "Fix the login race", comments: [] },
  work_item_turns: { item: "t-1", key: "ENG-42", turns: [], complete: true },
};

let asked: { kind: string; params: Record<string, unknown> }[];
let posted: { tool: string; args: Record<string, unknown> }[];

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  vi.spyOn(Date, "now").mockReturnValue(NOW);
  asked = [];
  posted = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      const tool = decodeURIComponent(String(url).split("/operator/act/")[1] ?? "");
      const body = JSON.parse(init.body as string) as { args: Record<string, unknown> };
      posted.push({ tool, args: body.args });
      return new Response(
        JSON.stringify({
          tool,
          outcome: "applied",
          position: "CREWLET_TRACKER_LOG@1:99",
          receipt: {},
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  resetPageContextForTest();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  localStorage.clear();
  reloadForTest();
  location.hash = "#/";
});

/** Everything a task's frames read, answered from fixtures, around `children`. */
function mount(
  children: ReactNode,
  {
    answers = {},
    viewer = JANE,
    agents = [],
    org = ORG,
  }: {
    answers?: Record<string, Answer>;
    viewer?: Record<string, unknown>;
    agents?: Record<string, unknown>[];
    org?: Record<string, unknown>;
  } = {},
) {
  const store = new Store();
  store.applyHealth(healthFrame({ nodes: 1 }));
  store.applyOrg(withDerived(org) as never);
  store.applySeats(agents as never);
  const socket = new LiveSocket(store);
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    asked.push({ kind: what, params: params ?? {} });
    const all: Record<string, Answer> = { ...QUIET, viewer, ...answers };
    if (what in all) {
      const answer = all[what];
      return typeof answer === "function"
        ? (answer as (p: Record<string, unknown>) => Promise<unknown>)(params ?? {})
        : Promise.resolve(answer);
    }
    return Promise.resolve({});
  }) as typeof socket.query;
  const view = render(
    <ToastProvider>
      <LayerHost>
        <ClientContext.Provider value={{ store, socket }}>
          <FrameReadings>
            <Router>{children}</Router>
          </FrameReadings>
        </ClientContext.Provider>
      </LayerHost>
    </ToastProvider>,
  );
  return { ...view, store };
}

/**
 * Lets everything the screen asked land: every read the socket was asked and
 * every write the act route took, and what their answers drew, including the
 * reads those renders asked in turn (see `settled`).
 */
async function settle() {
  await settled(
    () => asked.length,
    () => posted.length,
  );
}

/** The reason a write control is disabled with, off the kit's described-by. */
function reasonOf(button: HTMLElement): string {
  return (button.getAttribute("aria-describedby") ?? "")
    .split(/\s+/)
    .map((id) => document.getElementById(id)?.textContent ?? "")
    .join(" ");
}

/** The rail alone, read-only (no page write around it). */
function rail(d: WorkItemDetail, p: WorkProjectDetail | null = project(), chrome = {}) {
  return mount(<ItemRail detail={d} chrome={chrome} project={p} now={NOW} />);
}

/** The value cell of a rail row, found by its label. */
const rowValue = (label: string) => screen.getByText(label).nextElementSibling as HTMLElement;

// ---------------------------------------------------------------------------
// The rail: what a value CLAIMS
// ---------------------------------------------------------------------------

// A DUE DATE STANDS ON THE COMPANY'S CALENDAR, AS THE BOARD'S DOES. The rail
// read "1d ago" in grey for a task two company days late that every row and
// calendar day drew red, and printed a far date twice ("Nov 09, 2026 /
// Nov 09, 2026"). It now prints the engine's standing — whole days, overdue
// only for open work — in the danger tone when it is late.
test("the due date reads the engine's standing, in the danger tone when late", async () => {
  rail(
    detail({
      task: task({ due_at: "2031-04-14T12:00:00Z" }),
      due_standing: { days: -2, overdue: true },
    }),
  );
  await settle();
  const due = rowValue("Due");
  expect(due.textContent).toContain("2 days overdue");
  expect(due.querySelector(".task-date.overdue")).toBeTruthy();
  cleanup();
  rail(detail({ task: task({ due_at: "2031-11-09T12:00:00Z" }), due_standing: { days: 207 } }));
  await settle();
  const far = rowValue("Due");
  expect(far.textContent).toContain("in 207 days");
  expect(far.querySelector(".task-date.overdue")).toBeNull();
  // THE DATE ONCE: the absolute form is drawn a single time.
  const date = far.querySelector(".task-date [title]")?.textContent ?? "";
  expect(far.textContent!.split(date).length - 1).toBe(1);
});

// A DAY PICKED IS THE DAY SHOWN, to every reader. The engine stores a day as
// the company's midnight; this suite reads in Berlin, west of a Tokyo company,
// where that midnight is the afternoon before, so the rail read Nov 29 for a
// due date picked as Nov 30 and opened its editor on the 29th. Mutation: draw
// the instant on the reader's clock and both read a day early.
test("a due and a start date read as the company's day, and open their editor on it", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    org: { ...ORG, timezone: "Asia/Tokyo" },
    answers: {
      work_item: detail({
        task: task({
          due_at: "2026-11-29T15:00:00Z",
          due_all_day: true,
          start_at: "2026-11-19T15:00:00Z",
        }),
      }),
    },
  });
  await settle();
  expect(rowValue("Due").textContent).toContain("Nov 30, 2026");
  expect(rowValue("Due").textContent).not.toContain("Nov 29");
  expect(rowValue("Start").textContent).toContain("Nov 20, 2026");
  fireEvent.click(pencil("Change the due date of eng-42"));
  await settle();
  expect((screen.getByLabelText("Due date of ENG-42") as HTMLInputElement).value).toBe(
    "2026-11-30",
  );
});

test("a standing reads in whole calendar days, and late only where the engine says so", () => {
  expect(standingWords({ days: 0 })).toBe("today");
  expect(standingWords({ days: 1 })).toBe("tomorrow");
  expect(standingWords({ days: 42 })).toBe("in 42 days");
  expect(standingWords({ days: -1, overdue: true })).toBe("1 day overdue");
  expect(standingWords({ days: -2, overdue: true })).toBe("2 days overdue");
  // FINISHED WORK PAST ITS DATE IS DONE, NOT LATE.
  expect(standingWords({ days: -2 })).toBe("2 days ago");
  expect(standingWords({ days: -1 })).toBe("yesterday");
});

// A CHOICE STORES THE OPTION'S ID — which is what lets a company rename an
// option without orphaning every task that chose it — so a rail that showed
// the stored value would print a uuid under a field heading.
test("a custom field renders by its name, with its option's own word", async () => {
  rail(
    detail({
      fields: [{ id: "f-sev", slug: "severity", name: "Severity", type: "dropdown", value: "o-1" }],
    }),
  );
  await settle();
  expect(screen.getByText("Severity")).toBeTruthy();
  expect(screen.getByText("High")).toBeTruthy();
  expect(screen.queryByText("o-1")).toBeNull();
});

// A VALUE A FILTER CANNOT REACH SAYS SO IN A WORD. "Archived", "from another
// tracker" and "undeclared" are three different facts.
test("a value whose declaration was archived is marked as such", async () => {
  rail(
    detail({
      fields: [
        {
          id: "f-sev",
          slug: "severity",
          name: "Severity",
          type: "dropdown",
          value: "o-1",
          hidden: true,
        },
      ],
    }),
  );
  await settle();
  expect(screen.getByText("archived")).toBeTruthy();
});

// AN ITEM SET ASIDE UNTIL A DATE SAYS WHY, as whoever set the wait said it,
// and whether it still waits is the ENGINE's flow (ADR-0162), never the
// browser's clock: each start below is on the other side of now from what its
// flow says, and the label follows the flow.
test("an item's wait is labelled by the engine's flow, never by the browser's clock", async () => {
  const reason = "The vendor's window opens Monday";
  const flow = (state: string, cause: string, until: string | null) => ({
    state,
    cause,
    since: null,
    until,
    reason: cause === "start" ? reason : "",
  });
  rail(
    detail({
      task: task({ start_at: "2001-04-20T00:00:00Z", wait_reason: reason }),
      flow: flow("waiting", "start", "2001-04-20T00:00:00Z"),
    }),
  );
  await settle();
  expect(rowValue("Waits for").textContent).toBe(reason);
  expect(rowValue("Flow").textContent).toContain("Waiting");
  cleanup();
  rail(
    detail({
      task: task({ start_at: "2999-04-20T00:00:00Z", wait_reason: reason }),
      flow: flow("due", "", null),
    }),
  );
  await settle();
  expect(screen.queryByText("Waits for")).toBeNull();
  expect(rowValue("Waited for").textContent).toBe(reason);
  expect(rowValue("Flow").textContent).toContain("Start passed");
  cleanup();
  rail(
    detail({
      task: task({ status: "todo", start_at: "2999-04-20T00:00:00Z", wait_reason: reason }),
    }),
  );
  await settle();
  expect(rowValue("Wait reason").textContent).toBe(reason);
  expect(screen.queryByText("Flow")).toBeNull();
  cleanup();
  rail(detail({ task: task({ start_at: "2999-04-20T00:00:00Z" }) }));
  await settle();
  expect(screen.queryByText("Waits for")).toBeNull();
});

// A HOLD SAYS WHERE IT IS LIFTED, beside why it holds: the seat's own page
// for a paused seat (its pause and Resume), the models for a model limit, and
// a hand-off for an item nobody holds.
test("a held item's flow row links where its hold is lifted", async () => {
  const held = (cause: string, assignee: string) =>
    detail({
      task: task({ assignee }),
      flow: { state: "held", cause, since: null, until: null, reason: "" },
    });
  rail(held("paused", "swe"));
  await settle();
  const seat = within(rowValue("Flow")).getByRole("link", { name: "Open swe" });
  expect(seat.getAttribute("href")).toBe(href(["company", "org", "seats", "swe"]));
  cleanup();
  rail(held("limit", "swe"));
  await settle();
  expect(
    within(rowValue("Flow")).getByRole("link", { name: "Open the models" }).getAttribute("href"),
  ).toBe(href(["settings", "models"]));
  cleanup();
  rail(held("nobody", ""));
  await settle();
  expect(within(rowValue("Flow")).getByRole("button", { name: /^Assign/ })).toBeTruthy();
});

// AN ITEM IN PROGRESS SAYS WHY IT IS NOT MOVING above its title, with the
// seat's reset where the engine knows it; the ordinary `moving` says nothing.
test("an item held by its seat's model limit says so, and until when", () => {
  const held = detail({
    flow: { state: "held", cause: "limit", since: null, until: "2031-04-16T13:00:00Z", reason: "" },
  });
  render(<>{itemFlags(held)}</>);
  const tag = screen.getByText(/^Held · until /);
  expect(tag.closest("[title]")?.getAttribute("title")).toMatch(
    /^Held until .+: its assignee is out of its model limit$/,
  );
  cleanup();
  const moving = { state: "moving", cause: "", since: null, until: null, reason: "" };
  expect(itemFlags(detail({ flow: moving }))).toBeUndefined();
});

// AN ABSENT VALUE IS A MARKED ABSENCE, never a zero: zero is a measurement,
// and an unestimated task is one nobody has sized.
test("an unestimated task shows a marked absence rather than a zero", async () => {
  rail(detail());
  await settle();
  const estimate = rowValue("Estimate");
  expect(estimate.textContent).toContain("Not estimated");
  expect(estimate.textContent).not.toContain("0m");
  expect(estimate.textContent).not.toMatch(/\b0 points\b/);
});

// `none` IS A VALUE THE ENGINE MINTS — a create defaults the field to it and
// a change can set it back — so the rail answers what the field is SET TO, in
// the word, with the change that set it.
test("a priority of none is the word, with the change that set it", async () => {
  rail(
    detail({
      task: task({ priority: "none" }),
      history: [
        {
          id: "h-1",
          kind: "fields",
          actor: "agent-ceo",
          at: "2031-04-16T09:00:00Z",
          log_seq: 1,
          fields: { priority: { from: "high", to: "none" } },
        },
      ],
    }),
  );
  await settle();
  const value = rowValue("Priority");
  expect(value.textContent).toContain("No priority");
  expect(value.textContent).not.toContain(EMPTY_VALUE);
  expect(value.querySelector(".crewlet-property-list__set-by")!.textContent).toContain(
    "set by agent-ceo",
  );
});

// AN ABSENT PRIORITY IS STILL A DASH, with no attribution: no value reached
// this build at all.
test("a task carrying no priority at all still dashes", async () => {
  const { container } = rail(detail());
  await settle();
  expect(rowValue("Priority").textContent).toBe(`${EMPTY_VALUE}Not set`);
  expect(container.querySelectorAll(".crewlet-property-list__set-by")).toHaveLength(0);
});

// THE PROJECT IS THE TASK'S ADDRESS: the name is what a person calls it and
// the key is what everything is addressed by, so the row carries both — and
// the key alone while the project read has not answered.
test("the rail names the project and its key, and links to its board", async () => {
  rail(detail());
  await settle();
  const value = rowValue("Project");
  expect(value.textContent).toContain("Engineering");
  expect(value.textContent).toContain("ENG");
  expect(value.querySelector("a")!.getAttribute("href")).toBe(href(["worklet", "ENG"]));
});

test("the project row falls back to the key alone", async () => {
  rail(detail(), null);
  await settle();
  expect(rowValue("Project").textContent).toBe("ENG");
});

// A HAND-OFF COUNT IS A BUDGET: the engine refuses the next hand-off at its
// own limit, served beside the count, so the warning is exactly where the
// refusals start — and moves with the budget, which is read, never held.
test("the hand-off warning is at the engine's budget", async () => {
  const at = (reassignments: number, budget: number) => {
    cleanup();
    rail(detail({ task: task({ reassignments }), reassignment_budget: budget }));
  };
  at(7, 8);
  await settle();
  expect(screen.getByText(/Handed over 7 of the 8 times the engine allows/)).toBeTruthy();
  expect(screen.queryByText(/the next hand-off will be refused/)).toBeNull();

  at(8, 8);
  await settle();
  expect(screen.getByText(/Handed over 8 of the 8 times the engine allows/)).toBeTruthy();
  expect(screen.getByText(/the next hand-off will be refused/)).toBeTruthy();

  at(3, 3);
  await settle();
  expect(screen.getByText(/the next hand-off will be refused/)).toBeTruthy();
});

// WHAT A TASK HAS COST IS ITS OWN COUNTERS, in tokens — the task's `spend`,
// the same count its turn cards and its board card read — and never money.
test("the cost is the task's own turns, tokens and agent time, and no price", async () => {
  const { container } = rail(
    detail({ task: task({ spend: { turns: 2, tokens: 79_600, wall_ms: 1_200_000 } }) }),
  );
  await settle();
  const cost = container.querySelector(".task-cost")!;
  // TERM THEN FIGURE in each group, as a definition list requires; the
  // stylesheet draws the figure above.
  const pairs = [...cost.children].map((group) =>
    [...group.children].map((el) => `${el.tagName}:${el.textContent}`),
  );
  expect(pairs).toEqual([
    ["DT:turns", "DD:2"],
    ["DT:tokens", "DD:79.6k"],
    ["DT:agent time", "DD:20m"],
  ]);
  expect(container.textContent).not.toMatch(/[$€£]|USD|cost_usd/);

  cleanup();
  rail(detail());
  await settle();
  expect(screen.getByText("No agent turn has been charged to it yet.")).toBeTruthy();

  // A CHARGE WITH NO TURN IS STILL A CHARGE: a segment continuing a turn
  // counted elsewhere adds tokens and time and no turn, and the panel shows it.
  cleanup();
  const charged = rail(
    detail({ task: task({ spend: { turns: 0, tokens: 5_000, wall_ms: 60_000 } }) }),
  );
  await settle();
  expect(charged.container.querySelector(".task-cost")?.textContent).toContain("5,000");
  expect(screen.queryByText("No agent turn has been charged to it yet.")).toBeNull();
});

// WATCHING AND MUTED ARE DIFFERENT FACTS AND BOTH TRAVEL.
test("a muted watcher is listed and said to be muted", async () => {
  rail(detail({ task: task({ watchers: ["ada", "swe"], muted: ["swe"] }) }), project(), {
    seatName: (h: string) => (h === "swe" ? "SWE" : h),
  });
  await settle();
  expect(screen.getByText("Watching")).toBeTruthy();
  expect(screen.getByText("Muted: SWE")).toBeTruthy();
});

// ROUTING IS SHOWN ONLY WHERE IT HAS MOVED.
test("a task routed where it was filed says so once", async () => {
  rail(detail({ task: task({ filed_unit: "platform", routing_unit: "platform" }) }));
  await settle();
  expect(screen.queryByText("Routes to")).toBeNull();
  cleanup();
  rail(detail({ task: task({ filed_unit: "platform", routing_unit: "payments" }) }));
  await settle();
  expect(screen.getByText("Routes to")).toBeTruthy();
});

// A TEAM IS DRAWN BY ITS NAME AND FOLLOWED BY ITS KEY; one the chart has lost
// is a finding, unlinked; and a row with no resolution still reads and links.
test("a unit reads as the team's name and links by the stored key", async () => {
  rail(
    detail({
      task: task({ filed_unit: "eng", routing_unit: "plat" }),
      units: {
        filed: { key: "eng", name: "Core Engineering", resolved: true },
        routing: { key: "plat", name: "Platform", resolved: true },
      },
    }),
  );
  await settle();
  expect(screen.getByText("Core Engineering").closest("a")?.getAttribute("href")).toContain(
    "unit=eng",
  );
  expect(screen.getByText("Platform").closest("a")?.getAttribute("href")).toContain("unit=plat");
  expect(screen.queryByText("eng")).toBeNull();
});

// IT RAN OUT OF THE RAIL: an inline `.truncate` link cuts nothing, at the caption's
// size. Now the kit's link at the rail's size around the kit's cutting text.
test("a long unit name is cut in its cell, not by the rail's edge", async () => {
  rail(
    detail({
      task: task({ filed_unit: "eng", routing_unit: "eng" }),
      units: {
        filed: { key: "eng", name: "Core Engineering", resolved: true },
        routing: { key: "eng", name: "Core Engineering", resolved: true },
      },
    }),
  );
  await settle();
  const name = screen.getByText("Core Engineering");
  expect(name.className).toContain("crewlet-text--truncate");
  expect(name.closest("a")?.classList.contains("t-link")).toBe(false);
});

test("a unit the chart has lost is marked rather than linked", async () => {
  rail(
    detail({
      task: task({ filed_unit: "dissolved", routing_unit: "dissolved" }),
      units: {
        filed: { key: "dissolved", resolved: false },
        routing: { key: "dissolved", resolved: false },
      },
    }),
  );
  await settle();
  const pill = screen.getByTitle("The current org chart has no such unit");
  expect(pill.textContent).toBe("dissolved");
  expect(pill.closest("a")).toBeNull();
});

// WHO SET IT: a property names the change that put the value there, and one
// the visible history does not name carries nothing rather than borrowing the
// oldest line still visible.
test("a property names the change that set it, and only that change", async () => {
  const { container } = rail(
    detail({
      task: task({ assignee: "ada", points: 3 }),
      history: [
        {
          id: "h-2",
          kind: "assignee",
          actor: "bo",
          actor_kind: "human",
          at: "2031-04-16T09:00:00Z",
          log_seq: 2,
          fields: { assignee: { from: "", to: "ada" } },
        },
      ],
    }),
  );
  await settle();
  const lines = [...container.querySelectorAll(".crewlet-property-list__set-by")].map(
    (el) => el.textContent,
  );
  expect(lines).toHaveLength(1);
  expect(lines[0]).toContain("bo");
});

// ---------------------------------------------------------------------------
// Relations and pages
// ---------------------------------------------------------------------------

// THE DERIVED HALF OF A DEPENDENCY IS THE ONE NOBODY AUTHORED, so calling both
// ends "waiting on" would tell a reader their task is blocked by the task it
// is blocking.
test("a dependency is named from the end it is read at", () => {
  expect(linkHeading({ kind: "waiting_on", other: "x" })).toBe("Waiting on");
  expect(linkHeading({ kind: "waiting_on", other: "x", derived: true })).toBe("Blocks");
  expect(linkHeading({ kind: "duplicates", other: "x" })).toBe("Duplicates");
  expect(linkHeading({ kind: "duplicates", other: "x", derived: true })).toBe("Duplicated by");
  expect(linkHeading({ kind: "linked", other: "x" })).toBe("Related");
});

// THE TASK IT IS FILED UNDER, BY NAME — "Part of LEAD-12 · 2.4 release" — off
// the detail's own `parent`, and each relation under the word its end earns.
test("relations name the parent and each link from this end", async () => {
  mount(
    <Relations
      detail={detail({
        task: task({ parent: "t-12" }),
        parent: { id: "t-12", key: "LEAD-12", title: "2.4 release", status: "in_progress" },
        links: [
          { kind: "waiting_on", other: "t-2", key: "ENG-2", title: "the blocker" },
          { kind: "waiting_on", other: "t-3", key: "ENG-3", title: "the dependent", derived: true },
        ],
      })}
      chrome={{}}
    />,
  );
  await settle();
  const part = screen.getByText("Part of").closest("a")!;
  expect(part.textContent).toContain("LEAD-12");
  expect(part.textContent).toContain("2.4 release");
  expect(part.getAttribute("href")).toBe(href(["worklet", "LEAD-12"]));
  expect(screen.getByText("Waiting on")).toBeTruthy();
  expect(screen.getByText("Blocks")).toBeTruthy();
});

// THE REPAIR AND THE FINDING ARE DIFFERENT STATES.
test("a pending mirror and a permanent one-sided edge read differently", async () => {
  mount(
    <Relations
      detail={detail({
        links: [
          { kind: "waiting_on", other: "t-2", key: "ENG-2", one_sided: true },
          {
            kind: "waiting_on",
            other: "t-4",
            key: "ENG-4",
            one_sided: true,
            one_sided_final: true,
          },
        ],
      })}
      chrome={{}}
    />,
  );
  await settle();
  expect(screen.getByText("mirror pending")).toBeTruthy();
  expect(screen.getByText("one-sided")).toBeTruthy();
});

// NO RELATIONS IS NO SECTION: a heading over nothing reads as a task whose
// relations failed to load.
test("a task with no relations draws no section", async () => {
  const { container } = mount(<Relations detail={detail()} chrome={{}} />);
  await settle();
  expect(container.textContent).toBe("");
});

// A PAGE LINK GOES TO THE PAGE'S ONE ADDRESS, BY ITS ID (`other`) — asserted
// through `pathOf`, the frame's one definition of where a page lives — and is
// named by the page's own title.
test("a linked page points at the page by its id and reads its title", async () => {
  mount(
    <ItemRail detail={detail({ links: [{ kind: "page", other: "p-1" }] })} chrome={{}} now={NOW} />,
    { answers: { page: { page: { id: "p-1", title: "Provisioner runbook" } } } },
  );
  await settle();
  const link = screen.getByText("Provisioner runbook").closest("a")!;
  expect(link.getAttribute("href")).toBe(href(pathOf({ kind: "page", id: "p-1" })));
  expect(link.getAttribute("href")).toBe("#/doclet/pages/p-1");
  expect(asked.find((a) => a.kind === "page")?.params).toEqual({ id: "p-1" });
});

// ---------------------------------------------------------------------------
// The atlas entries a task touches
// ---------------------------------------------------------------------------

const ORDERS_DB = summary("datastore", "orders-db");
const WEB_1 = summary("host", "web-1");
const ENTRIES: AtlasFixture = { nodes: [ORDERS_DB, WEB_1], edges: [] };

/** An id shaped like an entry's that the atlas holds no entry under. */
const GONE_ENTRY = "0198f0a0-0000-7000-8000-00000000dead";

const entryLinks = (...ids: string[]) => ids.map((other) => ({ kind: "atlas_entry", other }));

/** `atlas_named`, answered from the two entries above as the engine would. */
const named = (params: Record<string, unknown>) =>
  Promise.resolve(
    namedAnswer(
      ENTRIES,
      String(params.ids ?? "")
        .split(",")
        .filter(Boolean),
    ),
  );

/** A holder of Worklet who may change tasks and holds no Atlas. */
const NO_ATLAS = { ...JANE, grants: ["worklet", "doclet"] };

// AN ENTRY IS NOT A TASK. The rail drew every link that was not a page under
// Relations, so an entry's uuid stood there as a related task with no title.
test("the atlas entries a task touches are chips that open each entry, and no related task", async () => {
  mount(
    <ItemRail
      detail={detail({ links: entryLinks(ORDERS_DB.id, WEB_1.id) })}
      chrome={{}}
      now={NOW}
    />,
    { answers: { atlas_named: named } },
  );
  await settle();
  const group = screen.getByRole("region", { name: "Atlas entries" });
  expect(within(group).getByRole("button", { name: "web-1" })).toBeTruthy();
  expect(screen.queryByRole("region", { name: "Relations" })).toBeNull();
  const asks = asked.filter((a) => a.kind === "atlas_named");
  expect(asks.length).toBeGreaterThan(0);
  expect(asks.every((a) => a.params.ids === `${ORDERS_DB.id},${WEB_1.id}`)).toBe(true);
  // A READER OF THE RAIL ALONE CHANGES NOTHING: no chip is removable, and no
  // entry can be linked.
  expect(within(group).queryByRole("button", { name: /Unlink/ })).toBeNull();
  expect(within(group).queryByRole("button", { name: "Link an atlas entry" })).toBeNull();
  fireEvent.click(within(group).getByRole("button", { name: "orders-db" }));
  expect(decodeURIComponent(location.hash)).toContain(`peek=atlas:${ORDERS_DB.id}`);
});

test("a link to an entry the atlas no longer holds is said in words", async () => {
  mount(
    <ItemRail
      detail={detail({ links: entryLinks(ORDERS_DB.id, GONE_ENTRY) })}
      chrome={{}}
      now={NOW}
    />,
    { answers: { atlas_named: named } },
  );
  await settle();
  const group = screen.getByRole("region", { name: "Atlas entries" });
  expect(within(group).getByRole("button", { name: "orders-db" })).toBeTruthy();
  expect(within(group).getByText("1 entry is no longer in the atlas.")).toBeTruthy();
  expect(within(group).getByText("Missing entry")).toBeTruthy();
  expect(group.textContent).not.toContain(GONE_ENTRY);
});

// THE ATLAS IS GIVEN ON PURPOSE, so a reader without it is told how many
// entries the task names and nothing more. The fixture carries the links an
// answer read before the access was taken away would hold, so this case goes
// red if the gate in `EntryLinks` is removed: the atlas would be asked, and
// the names drawn.
test("a reader without Atlas reads only how many entries the task names, locked", async () => {
  const { container } = mount(<WorkItemPage id="ENG-42" />, {
    viewer: NO_ATLAS,
    answers: {
      work_item: detail({
        links: entryLinks(ORDERS_DB.id, WEB_1.id, GONE_ENTRY),
        entries_withheld: 3,
      }),
      atlas_named: named,
    },
  });
  await settle();
  const group = screen.getByRole("region", { name: "Atlas entries" });
  expect(group.textContent).toContain("3 atlas entries");
  expect(group.textContent).toContain("Needs Atlas access");
  expect(asked.some((a) => a.kind === "atlas_named")).toBe(false);
  expect(container.textContent).not.toContain("orders-db");
  expect(container.textContent).not.toContain("web-1");
  for (const id of [ORDERS_DB.id, WEB_1.id, GONE_ENTRY]) {
    expect(container.innerHTML).not.toContain(id);
  }
  expect(within(group).queryAllByRole("button")).toEqual([]);
});

// THE COUNT IS THE ENGINE'S, STATED: an answer that withheld no entry says 0,
// and the rail draws no locked count, whatever entry links the answer holds,
// rather than counting those links as withheld.
test("a reader without Atlas whose answer withheld no entry is shown no locked count", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    viewer: NO_ATLAS,
    answers: {
      work_item: detail({ links: entryLinks(ORDERS_DB.id, WEB_1.id), entries_withheld: 0 }),
      atlas_named: named,
    },
  });
  await settle();
  expect(screen.queryByRole("region", { name: "Atlas entries" })).toBeNull();
  expect(document.body.textContent).not.toContain("atlas entries");
});

test("a task naming no entry draws no group for a reader without Atlas", async () => {
  mount(<WorkItemPage id="ENG-42" />, { viewer: NO_ATLAS });
  await settle();
  expect(screen.queryByRole("region", { name: "Atlas entries" })).toBeNull();
});

test("a task naming no entry offers a writer the link control and nothing else", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  const group = screen.getByRole("region", { name: "Atlas entries" });
  expect(
    within(group)
      .getAllByRole("button")
      .map((b) => b.textContent),
  ).toEqual(["Link an atlas entry"]);
  expect(asked.some((a) => a.kind === "atlas_named")).toBe(false);
});

// THE ID THE TASK HOLDS IS WHAT A REMOVAL NAMES, and the gesture carries no
// version: it composes with whatever else moved on the task.
test("a chip's remove unlinks that entry from the task", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail({ links: entryLinks(ORDERS_DB.id, WEB_1.id) }),
      atlas_named: named,
    },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Unlink orders-db" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: "ENG-42", linked_entries: { remove: [ORDERS_DB.id] } },
    },
  ]);
});

test("a link to a missing entry is removed by the id the task holds", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: { work_item: detail({ links: entryLinks(GONE_ENTRY) }), atlas_named: named },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Unlink an entry no longer in the atlas" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: "ENG-42", linked_entries: { remove: [GONE_ENTRY] } },
    },
  ]);
});

// TWO MEMBERS OF ONE MERGED ENTRY ARE ONE ENTRY: the task holds both ids, the
// engine answers both under the entry they merged into, and one chip takes
// both off. Mutation: remove only the first stored id and a link stays behind.
test("two stored ids of one merged entry draw one chip, which unlinks both", async () => {
  const member = "0198f0a0-0000-7000-8000-0000000000aa";
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail({ links: entryLinks(ORDERS_DB.id, member) }),
      atlas_named: (params: Record<string, unknown>) =>
        Promise.resolve(
          namedAnswer(ENTRIES, String(params.ids).split(","), { [member]: ORDERS_DB.id }),
        ),
    },
  });
  await settle();
  const group = screen.getByRole("region", { name: "Atlas entries" });
  expect(within(group).getAllByRole("button", { name: "orders-db" })).toHaveLength(1);
  expect(
    asked
      .filter((a) => a.kind === "atlas_named")
      .every((a) => a.params.ids === `${ORDERS_DB.id},${member}`),
  ).toBe(true);
  fireEvent.click(within(group).getByRole("button", { name: "Unlink orders-db" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: "ENG-42", linked_entries: { remove: [ORDERS_DB.id, member] } },
    },
  ]);
});

test("Link an atlas entry picks from the atlas, less what the task names, and adds it", async () => {
  // THE DIALOG IS THE ATLAS'S CHUNK, brought in first for the reason the
  // peek's case below gives: a cold import is not what this holds.
  await loadChunk("atlas");
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail({ links: entryLinks(WEB_1.id) }),
      atlas_named: named,
      atlas_entries: entriesAnswer(ENTRIES),
    },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Link an atlas entry" }));
  const dialog = await screen.findByRole("dialog", { name: /Link an atlas entry to ENG-42/ });
  await settle();
  fireEvent.click(within(dialog).getByLabelText(/^Entry/));
  expect(screen.queryByRole("option", { name: /web-1/ })).toBeNull();
  fireEvent.mouseDown(screen.getByRole("option", { name: /orders-db/ }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Link entry" }));
  await settle();
  expect(posted).toEqual([
    { tool: "update_work_item", args: { item: "ENG-42", linked_entries: { add: [ORDERS_DB.id] } } },
  ]);
});

// ---------------------------------------------------------------------------
// Sub-tasks
// ---------------------------------------------------------------------------

// A FAILED SUBTREE READ IS NOT AN EMPTY ONE: the error is drawn where the rows
// would have been, and outranks rows a previous poll listed.
test("a refused subtree read says so rather than looking like a leaf", async () => {
  mount(<Subtasks rows={[]} error="bad_params" chrome={{}} />);
  await settle();
  expect(screen.getByText("Sub-tasks")).toBeTruthy();
  expect(screen.getByText(/The engine refused this request/)).toBeTruthy();
});

test("a refused poll says so even when children were listed before", async () => {
  mount(
    <Subtasks
      rows={[
        {
          flow: null,
          id: "t-2",
          key: "ENG-43",
          project: "ENG",
          title: "A child",
          type: "task",
          status: "todo",
          updated: "2031-04-16T09:00:00Z",
          version: 1,
        },
      ]}
      error="query_failed"
      chrome={{}}
    />,
  );
  await settle();
  expect(screen.getByText(/the engine failed to answer\./)).toBeTruthy();
  expect(screen.queryByText("A child")).toBeNull();
});

// AND A READ THAT ANSWERED MAY CONCLUDE THE TASK IS A LEAF: no card, and — for
// a task nobody may add to — nothing at all.
test("a task that answered with no children draws no card", async () => {
  const { container } = mount(<Subtasks rows={[]} error={null} chrome={{}} />);
  await settle();
  expect(container.textContent).toBe("");
});

test("the sub-task card counts what is done", async () => {
  mount(
    <Subtasks
      rows={[
        {
          flow: null,
          id: "a",
          key: "ENG-413",
          project: "ENG",
          title: "Backoff helper",
          type: "task",
          status: "done",
          status_group: "done",
          updated: "",
          version: 1,
        },
        {
          flow: null,
          id: "b",
          key: "ENG-414",
          project: "ENG",
          title: "Emit the count",
          type: "task",
          status: "in_progress",
          updated: "",
          version: 1,
        },
        {
          flow: null,
          id: "c",
          key: "ENG-416",
          project: "ENG",
          title: "e2e",
          type: "task",
          status: "todo",
          updated: "",
          version: 1,
        },
      ]}
      chrome={{}}
    />,
  );
  await settle();
  expect(screen.getByText("1 / 3")).toBeTruthy();
  expect(screen.getByRole("img", { name: "1 of 3 sub-tasks done" })).toBeTruthy();
});

// ---------------------------------------------------------------------------
// Activity
// ---------------------------------------------------------------------------

/** A change record of the task's own feed. */
function record(over: Partial<WorkActivityRecord>): WorkActivityRecord {
  return {
    id: "r-1",
    log_seq: 1,
    log_stream: "CREWLET_TRACKER_LOG",
    log_generation: 1,
    at: "2031-04-10T09:00:00Z",
    effective_at: "2031-04-10T09:00:00Z",
    kind: "created",
    actor: "jane",
    subject_kind: "task",
    subject_id: "t-1",
    project: "ENG",
    notified: false,
    ...over,
  };
}

// A HAND-OFF SAYS WHY. The reason a person gave is the change's excerpt — the
// one line the new holder is woken with — and it is quoted beside the change.
test("a hand-off is a sentence with its reason", () => {
  const chrome = { seatName: (h: string) => ({ swe: "SWE" })[h] ?? h };
  expect(changeSentence(record({ kind: "created" }), task(), chrome)).toEqual({
    what: "filed this in ENG",
    why: "",
  });
  expect(
    changeSentence(
      record({
        kind: "assignee",
        excerpt: "owns the provisioner",
        fields: { assignee: { from: "", to: "swe" } },
      }),
      task(),
      chrome,
    ),
  ).toEqual({ what: "assigned it to SWE", why: "owns the provisioner" });
});

// A CHANGE ROW IS A SENTENCE, with the actor in front of it: a checklist move
// says what happened to which list rather than printing the stored counts on
// both sides of an arrow, and a field sits mid-sentence in lower case.
test("a change reads as a sentence, a checklist move included", () => {
  const chrome = {};
  const said = (fields: WorkActivityRecord["fields"]) =>
    changeSentence(record({ kind: "checklist", fields }), task(), chrome).what;
  expect(said({ checklists: { from: "", to: "Acceptance: 0 of 4 done" } })).toBe(
    "added the Acceptance checklist (4 items)",
  );
  expect(
    said({ checklists: { from: "Acceptance: 0 of 4 done", to: "Acceptance: 1 of 4 done" } }),
  ).toBe("ticked 1 on Acceptance, 1 of 4 done");
  expect(
    said({
      checklists: {
        from: "Acceptance: 1 of 4 done, Rollout: 0 of 2 done",
        to: "Acceptance: 1 of 5 done",
      },
    }),
  ).toBe("added 1 item to Acceptance and removed the Rollout checklist");
  expect(
    changeSentence(
      record({ kind: "fields", fields: { priority: { from: "normal", to: "high" } } }),
      task(),
      chrome,
    ).what,
  ).toBe("changed the priority from normal to high");
  expect(
    changeSentence(
      record({ kind: "fields", fields: { due: { from: "2031-04-20T00:00:00Z", to: "" } } }),
      task(),
      chrome,
    ).what,
  ).toBe("cleared the due date");
  // A relation says which task joined it and which left, by its key — what
  // the engine records for a set is exactly those moves.
  expect(
    changeSentence(
      record({
        kind: "relations",
        fields: { blocking: { from: "", to: "", added: ["t-4"], removed: ["t-5"] } },
      }),
      task(),
      { taskKey: (id: string) => (id === "t-4" ? "ENG-4" : id === "t-5" ? "ENG-5" : "") },
    ).what,
  ).toBe("made it block ENG-4 and stopped it blocking ENG-5");
  // And any other set as members added to or removed from it.
  expect(
    changeSentence(
      record({ kind: "watchers", fields: { watchers: { from: "", to: "", added: ["ada"] } } }),
      task(),
      chrome,
    ).what,
  ).toBe("added ada to the watchers");
});

// WHO A CHANGE REACHED IS A QUIET DISCLOSURE AT THE END OF ITS LINE: a button
// that says it expands, inside the sentence, rather than a bold row of its own
// under every change.
test("who a change reached opens from the end of its line", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail(),
      work_activity: {
        records: [
          record({
            id: "r-9",
            kind: "status",
            notified: true,
            fields: { status: { from: "todo", to: "in_progress" } },
          }),
        ],
        complete: true,
      },
    },
  });
  await settle();
  const reached = screen.getByRole("button", { name: /Who this reached/ });
  expect(reached.getAttribute("aria-expanded")).toBe("false");
  expect(reached.closest("p")?.textContent).toContain("moved it to In progress");
  act(() => reached.click());
  expect(reached.getAttribute("aria-expanded")).toBe("true");
});

// A TURN CARD SAYS WHAT THE TURN DID AND WHAT THE REVIEWER ASKED FOR: "SWE ran
// turn 1", its phases, "sent back for another pass" with the reviewer's
// request quoted, the tools it called, wall time and tokens, and its trace.
test("a turn card shows the send-back notes", async () => {
  mount(
    <ol>
      <TurnCard
        turn={turn({
          sent_back: 1,
          summary: "Added a backoff helper to provisioner/dhcp.",
          review: "the timeout path has no test.",
          tools: [
            { name: "create_branch", calls: 1 },
            { name: "delegate", calls: 4 },
          ],
        })}
        chrome={{ seatName: (h: string) => (h === "swe" ? "SWE" : h) }}
        now={NOW}
      />
    </ol>,
  );
  await settle();
  const card = screen.getByRole("article", { name: "Turn 1" });
  expect(within(card).getByText("ran turn 1")).toBeTruthy();
  expect(within(card).getByText("sent back for another pass")).toBeTruthy();
  expect(within(card).getByText("the timeout path has no test.")).toBeTruthy();
  expect(within(card).getByText("Reviewer:")).toBeTruthy();
  expect(within(card).getByText("delegate ×4")).toBeTruthy();
  expect(within(card).getByText("14m 2s · 38.4k tokens")).toBeTruthy();
  expect(within(card).getByText("Trace").getAttribute("href")).toBe(
    href(["live", "turns", "run-1"]),
  );
  // Tokens only, never money.
  expect(card.textContent).not.toMatch(/[$€£]/);
});

// A TURN WITH NO COUNT HERE IS NOT NUMBERED, and a turn still out on its
// executor says it is parked rather than done.
test("a turn's pills say how it went, and only what is worth a pill", () => {
  expect(turnPills(turn())).toEqual([]);
  expect(turnPills(turn({ sent_back: 2 })).map((p) => p.label)).toEqual([
    "sent back 2 times for another pass",
  ]);
  expect(turnPills(turn({ outcome: "suspended" })).map((p) => p.label)).toEqual([
    "parked on its executor",
  ]);
  expect(turnPills(turn({ outcome: "failed" }))[0]?.variant).toBe("danger");
  expect(turnPills(turn({ outcome: "failed" }))[0]?.label).toBe("failed");
  expect(turnPills(turn({ outcome: "failed", failed_in: "review" }))[0]?.label).toBe(
    "failed in review",
  );
  // A PERSON'S STOP IS NOT A FAILURE, and is not drawn as one.
  expect(turnPills(turn({ outcome: "stopped" }))).toEqual([
    { label: "stopped by a person", variant: "neutral" },
  ]);
});

// A FAILED TURN SAYS WHICH STEP BROKE: the phase it failed in wears the cross
// and says "failed" to a screen reader, the phases that held keep their tick,
// and the wall time and tokens sit on their own line under the chips.
test("a failed turn marks the phase it broke in", async () => {
  mount(
    <ol>
      <TurnCard
        turn={turn({
          outcome: "failed",
          failed_in: "review",
          summary: "",
          tools: [{ name: "delegate", calls: 1 }],
        })}
        chrome={{}}
        now={NOW}
      />
    </ol>,
  );
  await settle();
  const card = screen.getByRole("article", { name: "Turn 1" });
  const phases = [...card.querySelectorAll(".task-phase")];
  expect(phases.map((p) => p.hasAttribute("data-failed"))).toEqual([false, true]);
  expect(phases[1]!.textContent).toContain("(failed)");
  expect(within(card).getByText("failed in review")).toBeTruthy();
  // No account recorded: one quiet line.
  expect(within(card).getByText("No summary. See the trace.")).toBeTruthy();
  // The meta line is its own row, after the tool chips.
  const meta = card.querySelector(".task-turn-meta")!;
  expect(meta.previousElementSibling?.classList.contains("task-turn-tools")).toBe(true);
  expect(within(meta as HTMLElement).getByText("Trace")).toBeTruthy();
});

// THE LIVE ROW IS THE TURN RUNNING ON *THIS* TASK, as the engine reads its
// flow: its assignee's turn while the flow says working and the seat is
// working. A turn the push charges to the task while the flow does not say
// working draws nothing: no turn is matched to the task here.
test("the live row appears only where the engine reads the item working", async () => {
  const on = (key: string, activity = "working") => ({
    handle: "swe",
    activity,
    turns: [
      {
        turn_id: "run-9",
        started_at: "2031-04-16T11:57:00Z",
        stage: "phases",
        work_item: { backend: "native", id: key === "ENG-42" ? "t-1" : "t-9", key, project: "ENG" },
      },
    ],
    // THE SEVENTH ROUND IN FLIGHT: `round_num` is zero-based.
    live_calls: [
      {
        turn_id: "run-9",
        phase: "execute",
        round_num: 6,
        rounds_used: 6,
        max_rounds: 25,
        versions: ZERO_VERSIONS,
      },
    ],
  });
  expect(liveOn([on("ENG-42")] as never, detail({ task: task({ assignee: "swe" }) }))).toBeNull();
  expect(liveOn([on("ENG-42", "stopped")] as never, WORKED)).toBeNull();
  expect(liveOn([on("ENG-42")] as never, WORKED)?.handle).toBe("swe");
  // READ THROUGH THE TURN AT WORK, never one whose run is over and can't be closed.
  const [done, now] = [on("ENG-42").turns[0]!, on("ENG-9").turns[0]!];
  const stuck = {
    ...on("ENG-42"),
    turns: [
      { ...done, turn_id: "run-8", stage: "parked" },
      { ...now, turn_id: "run-9" },
    ],
    ending: { turn_id: "run-8", at: "", stuck: true, holds_inbox: false },
  };
  expect(turnOf(liveOn([stuck] as never, WORKED))?.turn_id).toBe("run-9");

  mount(<WorkItemPage id="ENG-42" />, {
    agents: [on("ENG-42")],
    answers: {
      work_item: { ...WORKED, task: task({ assignee: "swe", spend: { turns: 2 } }) },
      work_item_turns: {
        item: "t-1",
        key: "ENG-42",
        turns: [turn({ ordinal: 2, turn_id: "run-2" })],
        complete: true,
      },
    },
  });
  await settle();
  // NAMED BY WHAT IT SHOWS, in order (WCAG 2.5.3): no label that leaves out
  // the words a voice-control reader would say.
  const live = screen.getByRole("link", { name: /^SWE is on turn 3 executing · round 7 of 25/ });
  expect(live.getAttribute("aria-label")).toBeNull();
  expect(live.textContent).toContain("Watch live");
  // BOTH ARE WATCH LINKS — the turn's Transcript, its running phase open —
  // where a settled turn's "Trace" is the record, on the Timeline.
  expect(live.getAttribute("href")).toBe(href(["live", "turns", "run-9"], { tab: "transcript" }));
  // AND THE PAGE BAR'S WAY TO WATCH IT.
  expect(screen.getByRole("link", { name: "Watch live" }).getAttribute("href")).toBe(
    href(["live", "turns", "run-9"], { tab: "transcript" }),
  );

  cleanup();
  mount(<WorkItemPage id="ENG-42" />, {
    agents: [on("ENG-42")],
    answers: { work_item: detail({ task: task({ assignee: "swe" }) }) },
  });
  await settle();
  expect(screen.queryByRole("link", { name: /is on turn/ })).toBeNull();
  expect(screen.queryByRole("link", { name: "Watch live" })).toBeNull();
});

// THE LIVE ROW NAMES THE ROUND AND THE PHASE THE SEAT'S PROFILE NAMES. It kept
// a private reading of the live call that took the zero-based `round_num` raw
// — no round at all during the first, one lower than the stepper and the peek
// after it — and called every phase but review "executing". It reads the task
// card's strip's words (`doingWords`), so a turn is described once.
test("the live row counts rounds from one and names the phase running", async () => {
  const working = (live_call: Record<string, unknown>) => ({
    handle: "swe",
    activity: "working",
    turns: [
      {
        turn_id: "run-9",
        started_at: "2031-04-16T11:57:00Z",
        stage: "phases",
        work_item: { backend: "native", id: "t-1", key: "ENG-42", project: "ENG" },
      },
    ],
    live_calls: [{ turn_id: "run-9", max_rounds: 25, ...live_call, versions: ZERO_VERSIONS }],
  });
  const liveText = async (live_call: Record<string, unknown>) => {
    cleanup();
    mount(<WorkItemPage id="ENG-42" />, {
      agents: [working(live_call)],
      answers: { work_item: WORKED },
    });
    await settle();
    return screen.getByRole("link", { name: /is on turn \d+ / }).textContent ?? "";
  };
  // The first round, in flight before any has come back.
  expect(await liveText({ phase: "execute", round_num: 0, rounds_used: 0 })).toContain(
    "executing · round 1 of 25",
  );
  expect(await liveText({ phase: "execute", round_num: 6, rounds_used: 6 })).toContain(
    "executing · round 7 of 25",
  );
  // Reading context is not executing.
  const reading = await liveText({ phase: "context", round_num: -1 });
  expect(reading).toContain("reading context");
  expect(reading).not.toContain("executing");
});

// HOW LONG IT HAS RUN IS THE PROFILE CARD'S CLOCK: seconds under a minute.
// The list's short age read a sub-minute turn as "for 0m" while the seat's own
// card said "0s" of the same turn.
test("the live row says a sub-minute turn's seconds, as the profile does", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    agents: [
      {
        handle: "swe",
        activity: "working",
        turns: [
          {
            turn_id: "run-9",
            started_at: new Date(NOW - 30_000).toISOString(),
            stage: "phases",
            work_item: { backend: "native", id: "t-1", key: "ENG-42", project: "ENG" },
          },
        ],
        live_calls: [
          {
            turn_id: "run-9",
            phase: "execute",
            round_num: 1,
            max_rounds: 24,
            versions: ZERO_VERSIONS,
          },
        ],
      },
    ] as never,
    answers: { work_item: WORKED },
  });
  await settle();
  // THE PAGE'S CLOCK re-reads (the mocked) `Date.now` when the tab is shown.
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  const live = screen.getByRole("link", { name: /is on turn \d+ / }).textContent ?? "";
  expect(live).toContain("for 30s");
  expect(live).not.toContain("0m");
});

// OLDER COMMENTS ARE REACHABLE. The detail returns the newest page of a thread
// and a cursor nothing followed, so a conversation past fifty was invisible;
// "Earlier activity" asks for the page before the oldest one shown.
test("older comments are reachable", async () => {
  const comment = (id: string, at: string, body: string) => ({
    id,
    task: "t-1",
    author: "ada",
    author_kind: "agent",
    body,
    created_at: at,
  });
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_comments: (params: Record<string, unknown>) =>
        Promise.resolve(
          params.cursor === "c-50"
            ? {
                item: "t-1",
                key: "ENG-42",
                title: "x",
                comments: [comment("c-1", "2031-04-01T09:00:00Z", "the very first word")],
              }
            : {
                item: "t-1",
                key: "ENG-42",
                title: "x",
                comments: [comment("c-51", "2031-04-12T09:00:00Z", "the newest word")],
                next_cursor: "c-50",
              },
        ),
    },
  });
  await settle();
  expect(screen.getByText("the newest word")).toBeTruthy();
  expect(screen.queryByText("the very first word")).toBeNull();
  const earlier = screen.getByRole("button", { name: "Earlier activity" });
  // A CONTROL THAT LOOKS LIKE ONE: its chevron, without which the label read
  // as a heading over the feed.
  expect(earlier.querySelector("svg")).toBeTruthy();
  fireEvent.click(earlier);
  await settle();
  expect(asked.some((a) => a.kind === "work_comments" && a.params.cursor === "c-50")).toBe(true);
  expect(screen.getByText("the very first word")).toBeTruthy();
});

// AN EARLIER PAGE THAT FAILS KEEPS "EARLIER ACTIVITY", which asks it again,
// the failure said beside it rather than as a banner promising a retry
// nothing makes. Mutation: answer the failure with QueryState's banner again,
// and the caption is not there.
test("an earlier page that fails keeps Earlier activity, which asks it again", async () => {
  let failures = 1;
  const comment = (id: string, at: string, body: string) => ({
    id,
    task: "t-1",
    author: "ada",
    author_kind: "agent",
    body,
    created_at: at,
  });
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_comments: (params: Record<string, unknown>) =>
        params.cursor === "c-50" && failures-- > 0
          ? Promise.reject(new Error("unavailable"))
          : Promise.resolve({
              item: "t-1",
              key: "ENG-42",
              title: "x",
              ...(params.cursor === "c-50"
                ? { comments: [comment("c-1", "2031-04-01T09:00:00Z", "the very first word")] }
                : {
                    comments: [comment("c-51", "2031-04-12T09:00:00Z", "the newest word")],
                    next_cursor: "c-50",
                  }),
            }),
    },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Earlier activity" }));
  await settle();
  expect(screen.getByText("Could not read the next page (unavailable). Try again.")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Earlier activity" }));
  await settle();
  expect(screen.getByText("the very first word")).toBeTruthy();
  expect(screen.queryByText(/Could not read the next page/)).toBeNull();
});

// THE FOUR ANSWERS OF "WHO THIS REACHED" KEEP THEIR SENTENCES: reached nobody,
// no such change here, beyond the retention window, and cannot say — four
// different facts, which a tracker that listed recipients would draw as one
// empty list.
test("the Woke answers keep their four empty sentences", async () => {
  const empty = (over: Partial<WorkRoutingAnswer>): WorkRoutingAnswer => ({
    record_id: "r-1",
    held: true,
    notified: true,
    delivery: "reached",
    addressed: 0,
    fallback: 0,
    recipients: [],
    ...over,
  });
  for (const [answer, title] of [
    [empty({}), "It announced, and reached nobody"],
    [empty({ held: false }), "No such change here"],
    [empty({ delivery: "swept" }), "Beyond the retention window"],
    [empty({ delivery: "unknown" }), "Cannot say"],
  ] as const) {
    cleanup();
    mount(<Routing answer={answer} chrome={{}} />);
    await settle();
    expect(screen.getByText(title)).toBeTruthy();
  }
});

// THE RETENTION WINDOW IS SAID AS A LENGTH. The answer carries the instant the
// horizon falls on, which the engine sets to its own clock less
// `inbox.retention_days`, so the whole days between it and now are the setting.
// An answer that names no horizon falls back to the inbox horizon by name.
test("a swept answer says how long recipients are kept", async () => {
  const swept = (retained_from?: string): WorkRoutingAnswer => ({
    record_id: "r-1",
    held: true,
    notified: true,
    delivery: "swept",
    ...(retained_from ? { retained_from } : {}),
    addressed: 0,
    fallback: 0,
    recipients: [],
  });
  const daysAgo = (n: number) => new Date(Date.now() - n * 86_400_000).toISOString();
  for (const [answer, sentence] of [
    [swept(daysAgo(30)), "Recipients are kept for 30 days. The change is still in history."],
    [swept(daysAgo(1)), "Recipients are kept for 1 day. The change is still in history."],
    [swept(), "Recipients are kept for the inbox horizon. The change is still in history."],
  ] as const) {
    cleanup();
    mount(<Routing answer={answer} chrome={{}} />);
    await settle();
    expect(screen.getByText(sentence)).toBeTruthy();
  }
});

// THE ACCENT SAYS WHERE THE READER IS, and this panel is about other people:
// whether a notice ASKED is its own mark, never a brand tint on the reason.
test("the Woke panel spends no accent, and 'asks' is its own mark", async () => {
  const { container } = mount(
    <Routing
      answer={{
        record_id: "r-1",
        held: true,
        notified: true,
        delivery: "reached",
        addressed: 1,
        fallback: 0,
        recipients: [
          { handle: "fe", reason: "assignee", addressed: true },
          { handle: "pm", reason: "reporter", addressed: false },
        ],
      }}
      chrome={{}}
    />,
  );
  await settle();
  expect(container.querySelectorAll(".crewlet-tag--brand")).toHaveLength(0);
  expect(screen.getAllByText("asks")).toHaveLength(1);
  expect(screen.getByText("1 asked")).toBeTruthy();
});

// ---------------------------------------------------------------------------
// Changes, as the signed-in person
// ---------------------------------------------------------------------------

// A READER WHO CANNOT CHANGE THE TASK SEES THE SAME PAGE, every control drawn
// and disabled with the sentence that says what would change that — never a
// hidden button, never a picker that silently does nothing — for each of the
// three readers who cannot act.
test.each([
  [
    "an anonymous reader",
    { login: "", grants: [], handle: "", owner: "", name: "", acts: [], anonymous: true },
    WRITE_REASONS.anonymous,
  ],
  ["a person the engine does not serve", { ...JANE, acts: [] }, WRITE_REASONS.not_served],
])("%s sees disabled controls with the reason", async (_who, viewer, reason) => {
  mount(<WorkItemPage id="ENG-42" />, { viewer });
  await settle();
  expect(document.querySelector(".task-readonly")?.textContent).toContain(reason);
  expect(document.querySelector(".task-readonly")?.textContent).toContain(
    "The fields, checklists and description are read-only here.",
  );
  const comment = screen.getByRole("button", { name: /^Comment$/ });
  expect(comment.getAttribute("aria-disabled")).toBe("true");
  expect(reasonOf(comment)).toContain(reason);
  const assign = screen.getByRole("button", { name: /^Assign$/ });
  expect(reasonOf(assign)).toContain(reason);
  // No pencil offers an edit the engine would refuse, and no pick is sent.
  expect(screen.queryByRole("button", { name: "Edit the title" })).toBeNull();
  expect(screen.queryByRole("button", { name: /Status of ENG-42/ })).toBeNull();
  // Nor is an atlas entry offered for linking by a reader who cannot change the task.
  expect(screen.queryByRole("button", { name: "Link an atlas entry" })).toBeNull();
  expect(posted).toEqual([]);
});

// A PICKER DRAWN AS ITS VALUE IS NAMED BY THAT VALUE FIRST, then by what it
// changes. Named "Status of ENG-42" while it showed the status, its name did
// not contain what is on screen (axe label-content-name-mismatch), so a
// person who says what they see reached nothing.
test("the rail's pickers are named by the value they show, then by what they change", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  for (const field of ["Status", "Labels"]) {
    const picker = screen.getByRole("button", { name: new RegExp(`, ${field} of ENG-42$`) });
    expect(picker.hasAttribute("aria-label"), field).toBe(false);
    // WHAT THE EYE GETS: the button's words less those only a screen reader hears.
    const seen = picker.cloneNode(true) as HTMLElement;
    seen
      .querySelectorAll(".crewlet-visually-hidden, .sr-only, [aria-hidden='true']")
      .forEach((node) => node.remove());
    const shown = (seen.textContent ?? "").trim();
    // A VALUE DRAWN AS A MARK ALONE (an empty value's dash) shows no words
    // for its name to start with, and is named by what the mark means.
    if (!shown) continue;
    expect(screen.getByRole("button", { name: `${shown}, ${field} of ENG-42` }), field).toBe(
      picker,
    );
  }
});

// A WRITER'S FIELD IS CHANGED WHERE IT IS READ, conditional on the version the
// page was drawn from — so a race lost to somebody else is refused, not
// overwritten.
test("a status picked in the rail is sent as the person, at the page's version", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(screen.getByRole("button", { name: /Status of ENG-42/ }));
  fireEvent.click(
    await screen
      .findByRole("menuitemradio", { name: "In review" })
      .catch(() => screen.findByRole("menuitem", { name: "In review" })),
  );
  await settle();
  expect(posted).toEqual([
    { tool: "update_work_item", args: { item: "ENG-42", if_match: 7, status: "in_review" } },
  ]);
});

// A TICK IS A GESTURE, applied to the checklists as they are when it lands —
// so it carries no version, and never loses to an agent that moved the status.
test("a checklist tick is sent without a version", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail({
        task: task({
          checklists: [
            {
              id: "l-1",
              name: "Done when",
              items: [
                { id: "i-1", name: "Retries with backoff", done: true },
                { id: "i-2", name: "An integration test covers it" },
              ],
            },
          ],
        }),
      }),
    },
  });
  await settle();
  expect(screen.getByText("1 / 2")).toBeTruthy();
  fireEvent.click(screen.getByRole("checkbox", { name: "An integration test covers it" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: "ENG-42", checklist: { op: "set_done", item: "i-2", done: true } },
    },
  ]);
});

// "+" FILES A SUB-TASK UNDER THIS TASK, in its project, its title on one line: a tab it was
// pasted with is a space.
test("a sub-task is filed under the task it was added from", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Add a sub-task" }));
  fireEvent.change(screen.getByRole("textbox", { name: "New sub-task of ENG-42" }), {
    target: { value: "e2e:\ta slow switch port" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Add" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "create_work_item",
      args: { title: "e2e: a slow switch port", project: "ENG", parent: "t-1" },
    },
  ]);
});

// FOLLOWING A TASK IS THE PERSON'S OWN, and carries no version either.
test("watch follows the task as the person", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Watch" }));
  await settle();
  expect(posted).toEqual([{ tool: "update_work_item", args: { item: "ENG-42", watch: true } }]);
});

// A COMMENT IS POSTED ON THE TASK — and a question put to one seat is an ask.
test("a comment is posted on the task", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.change(screen.getByRole("textbox", { name: "Comment on ENG-42" }), {
    target: { value: "Holding the port for 20s reproduces it." },
  });
  fireEvent.click(screen.getByRole("button", { name: /^Comment$/ }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "comment_on_work_item",
      args: { item: "ENG-42", body: "Holding the port for 20s reproduces it." },
    },
  ]);
});

// A REPLY SENT CLOSES ITS TARGET. The "Replying to" banner stayed over the
// field after the reply was posted, offering to cancel a reply already sent:
// the page's callback was one the composer only called from an answer mode
// this page never used.
test("a reply sent closes the banner that said who it answers", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_comments: {
        item: "t-1",
        key: "ENG-42",
        title: "Fix the login race",
        comments: [
          {
            id: "c-9",
            task: "t-1",
            author: "ada",
            author_kind: "agent",
            body: "Is the port flapping?",
            created_at: "2031-04-12T09:00:00Z",
          },
        ],
      },
    },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Reply" }));
  expect(screen.getByText(/^Replying to/)).toBeTruthy();
  fireEvent.change(screen.getByRole("textbox", { name: /^Reply to/ }), {
    target: { value: "Yes, every 20s." },
  });
  fireEvent.click(screen.getByRole("button", { name: /^Send$/ }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "comment_on_work_item",
      args: { item: "ENG-42", body: "Yes, every 20s.", reply_to: "c-9" },
    },
  ]);
  expect(screen.queryByText(/^Replying to/)).toBeNull();
});

// AN ASKED PERSON OPENS THE ITEM AND ANSWERS WITHOUT TRACKER. The engine
// answers the person an open ask names with the item AND its thread (the
// detail's `comments`) and takes their answer on it, so the page asks the
// tracker nothing else — no project, no subtasks, no paged history it would
// refuse — draws the thread it was handed, and offers the answer where the
// question was put to them. The CONTROL is an ask put to somebody else on the
// same page, which offers nothing. Mutation: ask the paged histories whatever
// the reader holds, or offer the answer only to a Worklet holder, and a line
// here goes red.
test("an asked person opens the item and answers without Worklet", async () => {
  const ask = (id: string, to: string, question: string) => ({
    id,
    task: "t-1",
    author: "ada",
    author_kind: "agent" as const,
    body: question,
    created_at: "2031-04-12T09:00:00Z",
    ask: to,
    decision: {
      question,
      options: [
        { id: "eu", label: "EU first" },
        { id: "us", label: "US first" },
      ],
      recommended: "eu",
      role: "approver" as const,
    },
  });
  mount(<WorkItemPage id="ENG-42" />, {
    viewer: {
      login: "sam.ito",
      grants: ["doclet"],
      handle: "sam",
      owner: "sam",
      name: "Sam Ito",
      kind: "human",
      acts: ["comment_on_work_item"],
    },
    answers: {
      work_item: detail({
        comments: [
          ask("c-1", "sam", "Which region do we ship first?"),
          ask("c-2", "jane", "Who signs the release off?"),
        ],
      }),
    },
  });
  await settle();
  for (const kind of [
    "work_project",
    "work_items",
    "work_activity",
    "work_comments",
    "work_item_turns",
  ]) {
    expect(
      asked.some((a) => a.kind === kind),
      kind,
    ).toBe(false);
  }
  expect(
    screen.getByText(/You can read this task and answer what you were asked on it\./),
  ).toBeTruthy();
  // THE THREAD IT WAS HANDED, both asks drawn — and the answer offered on the
  // one put to them alone.
  const mine = screen.getAllByText("Which region do we ship first?")[0]!.closest("article")!;
  const theirs = screen.getAllByText("Who signs the release off?")[0]!.closest("article")!;
  expect(within(theirs).queryByRole("button", { name: "Accept" })).toBeNull();
  // NO REPLY BOX AND NO COMPOSER: the one write they may make is the answer.
  expect(screen.queryByRole("button", { name: "Reply" })).toBeNull();
  expect(screen.queryByRole("textbox", { name: "Comment on ENG-42" })).toBeNull();
  fireEvent.click(within(mine).getByRole("button", { name: "Accept" }));
  await settle();
  expect(posted).toEqual([
    { tool: "comment_on_work_item", args: { item: "ENG-42", answers: "c-1", choice: "eu" } },
  ]);
});

// A THREAD FOLDS A LONG COMMENT, so the choice that approves one exact thing
// (ADR-0125) is sent from under the whole question, the newest's too.
// Mutation: leave the comment's act off its answer, and Accept sends it.
test("an approving choice in the thread is sent from under the whole question", async () => {
  const script = Array.from({ length: 60 }, (_, i) => `echo "step ${i + 1}"`).join("\n");
  mount(<WorkItemPage id="ENG-42" />, {
    viewer: {
      login: "sam.ito",
      grants: ["worklet"],
      handle: "sam",
      owner: "sam",
      name: "Sam Ito",
      kind: "human",
      acts: ["comment_on_work_item"],
    },
    answers: {
      work_comments: {
        item: "t-1",
        key: "ENG-42",
        title: "Fix the login race",
        comments: [
          {
            id: "c-1",
            task: "t-1",
            author: "ada",
            author_kind: "agent",
            body: `ada asks to run this.\n\n\`\`\`text\n${script}\n\`\`\``,
            created_at: "2031-04-12T09:00:00Z",
            ask: "sam",
            decision: {
              question: "May ada run a command on api-1 as ops?",
              options: [
                { id: "run", label: "Run it once" },
                { id: "not-now", label: "Not now" },
              ],
              recommended: "run",
              role: "approver",
            },
            act: { kind: "ssh_operate", approve: "run", digest: "ab".repeat(32), host: "api-1" },
          },
        ],
      },
    },
  });
  await settle();
  expect(screen.queryByRole("button", { name: "Accept" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Review and accept" }));
  await settle();
  expect(posted).toEqual([]);
  const review = screen.getByRole("dialog", { name: "May ada run a command on api-1 as ops?" });
  expect(review.querySelector(".exact-text")?.textContent).toBe(script);
  fireEvent.click(within(review).getByRole("button", { name: "Run it once" }));
  await settle();
  expect(posted).toEqual([
    { tool: "comment_on_work_item", args: { item: "ENG-42", answers: "c-1", choice: "run" } },
  ]);
});

/** Every REST write a remark gesture sends, answered as a landed tracker write. */
function recordRemarkWrites(): {
  method: string;
  url: string;
  body: unknown;
  key: string | null;
}[] {
  const sent: { method: string; url: string; body: unknown; key: string | null }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit = {}) => {
      sent.push({
        method: (init.method ?? "GET").toUpperCase(),
        url: String(url),
        body: typeof init.body === "string" ? JSON.parse(init.body) : undefined,
        key: ((init.headers ?? {}) as Record<string, string>)["Idempotency-Key"] ?? null,
      });
      return new Response(
        JSON.stringify({ outcome: "applied", position: "CREWLET_TRACKER_LOG@1:120", op_id: "k" }),
        { status: 200, headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" } },
      );
    }),
  );
  return sent;
}

/** A thread with one remark of the reader's, one of somebody else's, and one question of theirs. */
const REMARKS = {
  item: "t-1",
  key: "ENG-42",
  title: "Fix the login race",
  comments: [
    {
      id: "c-mine",
      task: "t-1",
      author: "jane",
      author_kind: "human",
      body: "The race is in the session refresh.",
      created_at: "2031-04-12T09:00:00Z",
    },
    {
      id: "c-theirs",
      task: "t-1",
      author: "ada",
      author_kind: "agent",
      body: "I can take the refresh path.",
      created_at: "2031-04-12T10:00:00Z",
    },
    {
      id: "c-ask",
      task: "t-1",
      author: "jane",
      author_kind: "human",
      body: "Can you reproduce it on staging?",
      ask: "ada",
      created_at: "2031-04-12T11:00:00Z",
    },
  ],
};

// A PERSON EDITS AND DELETES THEIR OWN REMARK, AND NOBODY ELSE'S. The task's
// thread offered Reply alone: the engine served a remark's rewrite and its
// take-down and the page reached neither. Edit and Delete sit on the reader's
// own remarks; a question of theirs takes Edit only, since the engine never
// takes a question down; somebody else's takes neither. Mutation: offer the
// controls on every remark, or Delete on a question, and a line here goes red.
test("Edit and Delete sit on the reader's own remarks only", async () => {
  mount(<WorkItemPage id="ENG-42" />, { answers: { work_comments: REMARKS } });
  await settle();
  const row = (text: string) => screen.getAllByText(text)[0]!.closest("article")!;
  const mine = row("The race is in the session refresh.");
  const theirs = row("I can take the refresh path.");
  const asking = row("Can you reproduce it on staging?");
  expect(within(mine).getByRole("button", { name: "Edit your comment" })).toBeTruthy();
  expect(within(mine).getByRole("button", { name: "Delete your comment" })).toBeTruthy();
  expect(within(theirs).queryByRole("button", { name: /^Edit/ })).toBeNull();
  expect(within(theirs).queryByRole("button", { name: /^Delete/ })).toBeNull();
  expect(within(asking).getByRole("button", { name: "Edit your question or answer" })).toBeTruthy();
  expect(within(asking).queryByRole("button", { name: /^Delete/ })).toBeNull();
});

// AN EDIT REWRITES THE REMARK IN PLACE through the engine's own route, keyed,
// and refuses to save words that did not change. Mutation: send the edit
// through the act route, or unkeyed, and the request below is not the one sent.
test("Edit rewrites the remark through its PATCH route, keyed", async () => {
  mount(<WorkItemPage id="ENG-42" />, { answers: { work_comments: REMARKS } });
  await settle();
  const sent = recordRemarkWrites();
  const mine = screen.getAllByText("The race is in the session refresh.")[0]!.closest("article")!;
  fireEvent.click(within(mine).getByRole("button", { name: "Edit your comment" }));
  const field = within(mine).getByRole("textbox", { name: "Your comment on ENG-42" });
  fireEvent.click(within(mine).getByRole("button", { name: "Save" }));
  await settle();
  expect(sent.filter((s) => s.method !== "GET")).toEqual([]);
  fireEvent.change(field, { target: { value: "The race is in the token refresh." } });
  fireEvent.click(within(mine).getByRole("button", { name: "Save" }));
  await settle();
  const edit = sent.find((s) => s.method === "PATCH");
  expect(new URL(edit!.url, "http://x").pathname).toBe("/worklet/items/t-1/comments/c-mine");
  expect(edit?.body).toEqual({ body: "The race is in the token refresh." });
  expect(edit?.key).toMatch(/^[0-9a-f-]{36}$/);
  expect(within(mine).queryByRole("textbox")).toBeNull();
});

// A REMOVAL IS CONFIRMED, then sent to the remark's DELETE route, keyed; and a
// remark taken down reads as removed, with no controls and no "(edited)".
// Mutation: send the removal on the first press, and nothing is confirmed.
test("Delete is confirmed, then takes the remark down through its DELETE route", async () => {
  mount(<WorkItemPage id="ENG-42" />, { answers: { work_comments: REMARKS } });
  await settle();
  const sent = recordRemarkWrites();
  const mine = screen.getAllByText("The race is in the session refresh.")[0]!.closest("article")!;
  fireEvent.click(within(mine).getByRole("button", { name: "Delete your comment" }));
  const dialog = await screen.findByRole("dialog", { name: "Delete your comment?" });
  expect(sent.filter((s) => s.method !== "GET")).toEqual([]);
  fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
  await settle();
  const removal = sent.find((s) => s.method === "DELETE");
  expect(new URL(removal!.url, "http://x").pathname).toBe("/worklet/items/t-1/comments/c-mine");
  expect(removal?.key).toMatch(/^[0-9a-f-]{36}$/);
  expect(screen.queryByRole("dialog", { name: "Delete your comment?" })).toBeNull();
});

test("a remark taken down reads as removed and offers nothing", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_comments: {
        ...REMARKS,
        comments: [
          {
            ...REMARKS.comments[0]!,
            body: "",
            removed: true,
            updated_at: "2031-04-13T09:00:00Z",
          },
        ],
      },
    },
  });
  await settle();
  const gone = screen.getByText("(this comment was removed)").closest("article")!;
  expect(within(gone).queryByRole("button")).toBeNull();
  expect(within(gone).queryByText("(edited)")).toBeNull();
});

// A TASK IN THE TRASH TAKES NO CHANGE, so its remarks offer neither gesture.
test("a task in the trash offers no Edit or Delete on its remarks", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail({
        task: task({ removed: { by: "jane", kind: "human", at: "2031-04-15T09:00:00Z" } }),
      }),
      work_comments: REMARKS,
    },
  });
  await settle();
  const mine = screen.getAllByText("The race is in the session refresh.")[0]!.closest("article")!;
  expect(within(mine).queryByRole("button", { name: /^Edit|^Delete/ })).toBeNull();
});

// AN OPTION IS HELD TO THE ENGINE'S CAP ON ITS OWN FIELD: past 80 bytes the
// ask was sent and refused with "Check what was entered", naming no field.
test("an ask's option past the engine's cap says so under it", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.change(screen.getByRole("textbox", { name: "Comment on ENG-42" }), {
    target: { value: "Which way do we ship?" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Ask…" }));
  await settle();
  fireEvent.click(screen.getByRole("checkbox", { name: /choose between options/ }));
  await settle();
  const long = "Hold the release until the accessibility audit of every study screen has finished";
  fireEvent.change(screen.getByRole("textbox", { name: "Option 1" }), {
    target: { value: long },
  });
  await settle();
  expect(long.length).toBe(DECISION_OPTION_MAX_BYTES + 1);
  const line = "This option is 1 character too long.";
  expect(document.body.textContent).toContain(line);
  const field = screen.getByRole("textbox", { name: "Option 1" });
  expect(
    document.getElementById(field.getAttribute("aria-describedby") ?? "")?.textContent,
  ).toContain(line);
});

// AN ASK'S QUESTION STARTS FROM THE COMMENT'S FIRST LINE, WHOLE. It was
// sliced to 200 characters — not even the engine's figure, which is 300 bytes —
// so a long opening line arrived as half a sentence nobody wrote. Past the cap
// the line under the field says by how much, and Ask is held until it is
// shortened.
test("an ask's question is prefilled whole and held past the engine's cap", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  const opening = `Which ${"region ".repeat(60)}do we ship first?`;
  fireEvent.change(screen.getByRole("textbox", { name: "Comment on ENG-42" }), {
    target: { value: `${opening}\nThe detail.` },
  });
  fireEvent.click(screen.getByRole("button", { name: "Ask…" }));
  await settle();
  fireEvent.click(screen.getByRole("checkbox", { name: /choose between options/ }));
  await settle();
  const question = screen.getByRole("textbox", {
    name: "What is being decided",
  }) as HTMLInputElement;
  expect(question.value).toBe(opening);
  expect(document.body.textContent).toContain(
    `This question is ${opening.length - DECISION_QUESTION_MAX_BYTES} characters too long.`,
  );
});

// AN ASK OFFERS AT MOST FOUR OPTIONS, the engine's cap (ADR-0100): past four
// they no longer sit side by side as one-press answers, and the person
// answering always has "Something else" beside them.
//
// Mutation: put the cap back at six, and a fifth option is offered.
test("an ask's options stop at four, the engine's cap", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.change(screen.getByRole("textbox", { name: "Comment on ENG-42" }), {
    target: { value: "Which region do we ship first?" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Ask…" }));
  await settle();
  fireEvent.click(screen.getByRole("checkbox", { name: /choose between options/ }));
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Add an option" }));
  fireEvent.click(screen.getByRole("button", { name: "Add an option" }));
  await settle();
  expect(screen.getAllByRole("textbox", { name: /^Option \d$/ })).toHaveLength(4);
  expect(screen.queryByRole("button", { name: "Add an option" })).toBeNull();
});

/**
 * Holds every write until `release` answers them all `applied` — the window a
 * second Enter lands in.
 */
function holdWrites(): { release: () => void } {
  const waiting: ((r: Response) => void)[] = [];
  vi.mocked(fetch).mockImplementation(async (url, init) => {
    const tool = decodeURIComponent(String(url).split("/operator/act/")[1] ?? "");
    const body = JSON.parse((init as RequestInit).body as string) as {
      args: Record<string, unknown>;
    };
    posted.push({ tool, args: body.args });
    return new Promise<Response>((resolve) => waiting.push(resolve));
  });
  return {
    release: () => {
      for (const answer of waiting.splice(0)) {
        answer(
          new Response(
            JSON.stringify({
              outcome: "applied",
              position: "CREWLET_TRACKER_LOG@1:99",
              receipt: {},
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          ),
        );
      }
    },
  };
}

// EVERY WAY INTO A PRESS TAKES THE BUTTON'S OWN GATE. A one-line form files on
// Enter and a comment sends on ⌘Enter, neither touching the button that
// refuses a press while one is out — so a second key before the first answer
// filed the sub-task twice and posted the comment twice, each under a new
// request id the engine rightly took for a second change.
test("a second Enter while the first is out files one sub-task and one comment", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  const writes = holdWrites();
  fireEvent.click(screen.getByRole("button", { name: "Add a sub-task" }));
  const line = screen.getByRole("textbox", { name: "New sub-task of ENG-42" });
  fireEvent.change(line, { target: { value: "e2e: a slow switch port" } });
  fireEvent.submit(line.closest("form")!);
  await settle();
  fireEvent.submit(line.closest("form")!);
  await settle();
  const comment = screen.getByRole("textbox", { name: "Comment on ENG-42" });
  fireEvent.change(comment, { target: { value: "Holding the port reproduces it." } });
  fireEvent.keyDown(comment, { key: "Enter", ctrlKey: true });
  await settle();
  fireEvent.keyDown(comment, { key: "Enter", ctrlKey: true });
  await settle();
  expect(posted.map((p) => p.tool)).toEqual(["create_work_item", "comment_on_work_item"]);
  await act(async () => writes.release());
  await settle();
});

// A CONDITIONAL EDIT WHILE A PRESS IS OUT IS NOT SENT: it carries the version
// the first press is about to move, so the engine could only refuse it — and
// the page then drew the person's own first press as somebody else's change.
test("a second Enter on the title sends one rename and reports no conflict", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  const writes = holdWrites();
  fireEvent.click(screen.getByRole("button", { name: "Edit the title" }));
  const title = screen.getByRole("textbox", { name: "Title of ENG-42" });
  fireEvent.change(title, { target: { value: "Switch ports flap under load" } });
  fireEvent.submit(title.closest("form")!);
  await settle();
  fireEvent.submit(title.closest("form")!);
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: "ENG-42", if_match: 7, title: "Switch ports flap under load" },
    },
  ]);
  await act(async () => writes.release());
  await settle();
});

// ---------------------------------------------------------------------------
// Every inline editor behaves one way
// ---------------------------------------------------------------------------

const pencil = (name: string | RegExp) => screen.getByRole("button", { name });
const dialogButton = async (name: string) =>
  within(await screen.findByRole("alertdialog")).getByRole("button", { name });

// ONLY THE TITLE ANSWERED ESCAPE, and it left focus on the page's body, so a
// keyboard reader started the page again. Mutation: drop `keys` from an editor.
test.each([
  ["the title", "Edit the title", "Title of ENG-42"],
  ["the description", /description$/i, "Description of ENG-42"],
  ["the due date", "Change the due date of eng-42", "Due date of ENG-42"],
  ["the start date", "Change the start date of eng-42", "Start date of ENG-42"],
])("Escape shuts %s and hands focus back to its pencil", async (_name, press, field) => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil(press));
  await settle();
  const box = screen.getByLabelText(field);
  fireEvent.keyDown(box, { key: "Escape" });
  await settle();
  expect(screen.queryByLabelText(field)).toBeNull();
  expect(document.activeElement).toBe(pencil(press));
  expect(posted).toEqual([]);
});

// AN EDIT THAT CHANGED SOMETHING IS ASKED ABOUT, whichever way out was pressed
// without meaning to: a whole description went with one Escape.
test("Escape on a changed draft asks first, and Keep editing keeps it", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil(/description$/i));
  await settle();
  const body = screen.getByLabelText("Description of ENG-42") as HTMLTextAreaElement;
  fireEvent.change(body, { target: { value: "A long thought." } });
  fireEvent.keyDown(body, { key: "Escape" });
  expect((await screen.findByRole("alertdialog")).textContent).toContain(
    "Your change to the description is not saved.",
  );
  fireEvent.click(await dialogButton("Keep editing"));
  await settle();
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect((screen.getByLabelText("Description of ENG-42") as HTMLTextAreaElement).value).toBe(
    "A long thought.",
  );
});

test("Discard shuts a changed draft and hands focus back to its pencil", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil(/description$/i));
  await settle();
  const body = screen.getByLabelText("Description of ENG-42");
  fireEvent.change(body, { target: { value: "A long thought." } });
  fireEvent.keyDown(body, { key: "Escape" });
  fireEvent.click(await dialogButton("Discard"));
  await settle();
  expect(screen.queryByLabelText("Description of ENG-42")).toBeNull();
  expect(document.activeElement).toBe(pencil(/description$/i));
  expect(posted).toEqual([]);
});

// THEY PILED UP: Due and Estimate open at once, each with a Save and a Cancel,
// in a 316px rail. Mutation: give each its own slot.
test("opening one of the rail's editors shuts the last", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil("Change the due date of eng-42"));
  await settle();
  fireEvent.click(pencil("Change the estimate of ENG-42"));
  await settle();
  expect(screen.queryByLabelText("Due date of ENG-42")).toBeNull();
  expect(screen.getByLabelText("Points of ENG-42")).toBeTruthy();
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(screen.getAllByRole("button", { name: "Save" })).toHaveLength(1);
});

// AN ESTIMATE'S FIELDS ARE LABELLED IN SIGHT: they said what they hold only
// by a placeholder ("points", "minutes"), which goes the moment a number is
// typed. Each name starts with the word on screen.
test("the estimate editor labels its two fields where they are seen", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil("Change the estimate of ENG-42"));
  await settle();
  for (const [shown, named] of [
    ["Points", "Points of ENG-42"],
    ["Minutes", "Minutes estimated for ENG-42"],
  ] as const) {
    const field = screen.getByLabelText(named) as HTMLInputElement;
    expect(field.closest("label")?.textContent).toBe(shown);
    expect(field.getAttribute("placeholder")).toBeNull();
  }
});

test("opening another of the rail's editors asks only if the last one changed", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil("Change the due date of eng-42"));
  await settle();
  fireEvent.change(screen.getByLabelText("Due date of ENG-42"), {
    target: { value: "2031-05-01" },
  });
  fireEvent.click(pencil("Change the estimate of ENG-42"));
  expect((await screen.findByRole("alertdialog")).textContent).toContain(
    "Your change to the due date is not saved.",
  );
  // KEPT: the first stays as typed and the second never opened.
  fireEvent.click(await dialogButton("Keep editing"));
  await settle();
  expect((screen.getByLabelText("Due date of ENG-42") as HTMLInputElement).value).toBe(
    "2031-05-01",
  );
  expect(screen.queryByLabelText("Points of ENG-42")).toBeNull();
  // DISCARDED: the press that asked is carried out.
  fireEvent.click(pencil("Change the estimate of ENG-42"));
  fireEvent.click(await dialogButton("Discard"));
  await settle();
  expect(screen.queryByLabelText("Due date of ENG-42")).toBeNull();
  expect(screen.getByLabelText("Points of ENG-42")).toBeTruthy();
});

// THE TWO PROSE EDITORS STAY OPEN TOGETHER: they are one draft for the assistant.
test("the title and the description do not shut each other", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil("Edit the title"));
  await settle();
  fireEvent.click(pencil(/description$/i));
  await settle();
  expect(screen.getByLabelText("Title of ENG-42")).toBeTruthy();
  expect(screen.getByLabelText("Description of ENG-42")).toBeTruthy();
});

// A REFUSED DATE WAS DROPPED: the editor shut on any answer, so the reader lost
// what they typed to read a refusal about it. THE ENGINE'S REFUSAL, code and
// mark: a stub without them is an answer nobody vouches for, which the press
// asks again for seconds after the case ends, into whichever case runs then.
test("a refused date stays in its editor", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      const tool = decodeURIComponent(String(url).split("/operator/act/")[1] ?? "");
      const body = JSON.parse(init.body as string) as { args: Record<string, unknown> };
      posted.push({ tool, args: body.args });
      return engineJson(
        { error: "invalid", tool, detail: "The due date is past the project's end." },
        422,
      );
    }),
  );
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil("Change the due date of eng-42"));
  await settle();
  const box = screen.getByLabelText("Due date of ENG-42");
  fireEvent.change(box, { target: { value: "2031-05-01" } });
  fireEvent.submit(box.closest("form")!);
  await settle();
  expect((screen.getByLabelText("Due date of ENG-42") as HTMLInputElement).value).toBe(
    "2031-05-01",
  );
  expect(screen.getByText(/The due date is past the project's end\./)).toBeTruthy();
  expect(posted).toEqual([
    { tool: "update_work_item", args: { item: "ENG-42", if_match: 7, due: "2031-05-01" } },
  ]);
});

// ESCAPE IN A PEEK'S FIELD IS THE FIELD'S: it closed the whole rail with the editor.
test("Escape in a peek's editor shuts the editor and leaves the peek open", async () => {
  mount(<ItemPeek itemKey="ENG-42" />);
  await settle();
  fireEvent.click(pencil("Change the due date of eng-42"));
  await settle();
  const event = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
  screen.getByLabelText("Due date of ENG-42").dispatchEvent(event);
  await settle();
  expect(event.defaultPrevented).toBe(true);
  expect(screen.queryByLabelText("Due date of ENG-42")).toBeNull();
});

// A PEEK STEPS TO THE NEXT TASK WITHOUT REMOUNTING, and Save would have sent the
// date typed on the first task to the second.
test("a draft does not follow the peek to another task", async () => {
  let step: (key: string) => void = () => {};
  function Stepped() {
    const [key, setKey] = useState("ENG-42");
    step = setKey;
    return <ItemPeek itemKey={key} />;
  }
  mount(<Stepped />, {
    answers: {
      work_item: async ({ id }: Record<string, unknown>) =>
        detail({ task: task({ id: `id-${String(id)}`, key: String(id) }) }),
    },
  });
  await settle();
  fireEvent.click(pencil("Change the due date of eng-42"));
  await settle();
  fireEvent.change(screen.getByLabelText("Due date of ENG-42"), {
    target: { value: "2031-05-01" },
  });
  act(() => step("ENG-43"));
  await settle();
  expect(screen.getByRole("button", { name: "Change the due date of eng-43" })).toBeTruthy();
  expect(screen.queryByLabelText(/^Due date of/)).toBeNull();
});

// A LONG TITLE COLLAPSED TO A SLIVER in a one-line box. It is now the kit's
// one-line textarea, whose Enter still saves as the form's did, and a pasted tab
// saves as a space: a title is one line.
test("the title's editor wraps its words, and Enter saves it", async () => {
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(pencil("Edit the title"));
  await settle();
  const title = screen.getByRole("textbox", { name: "Title of ENG-42" });
  expect(title.tagName).toBe("TEXTAREA");
  expect(title.getAttribute("aria-multiline")).toBe("false");
  fireEvent.change(title, { target: { value: "A title\tthat reads whole" } });
  fireEvent.keyDown(title, { key: "Enter" });
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: "ENG-42", if_match: 7, title: "A title that reads whole" },
    },
  ]);
});

// ---------------------------------------------------------------------------
// Where the rail cannot stand beside the column
// ---------------------------------------------------------------------------

/** The page measured narrower than the rail needs, as jsdom lays nothing out. */
function narrowPage(width = 390) {
  vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(width);
}

// THE RAIL FOLLOWED THE COLUMN, so who holds a task sat below every comment.
// Mutation: drop `ItemLead` from the column, or `ledAbove` from the rail.
test("a narrow page leads with the four fields, before the description", async () => {
  narrowPage();
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  const status = screen.getByRole("button", { name: /Status of ENG-42$/ });
  const edit = screen.getByRole("button", { name: /description$/i });
  expect(status.compareDocumentPosition(edit) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  const lead = status.closest(".task-lead") as HTMLElement;
  for (const label of ["Status", "Priority", "Assignee", "Due"]) {
    expect(within(lead).getByText(label)).toBeTruthy();
  }
  expect(within(lead).queryByText("Reporter")).toBeNull();
  // NO ASIDE, AND NOTHING STATED TWICE.
  expect(document.querySelector("aside.task-rail")).toBeNull();
  expect(screen.getAllByText("Status")).toHaveLength(1);
});

test("a narrow page folds the rest of the rail before the activity", async () => {
  narrowPage();
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  expect(screen.queryByText("Reporter")).toBeNull();
  const details = screen.getByRole("button", { name: "Details" });
  const activity = screen.getByRole("heading", { name: "Activity" });
  expect(details.compareDocumentPosition(activity) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  fireEvent.click(details);
  await settle();
  expect(screen.getByText("Reporter")).toBeTruthy();
  expect(screen.getAllByText("Status")).toHaveLength(1);
});

// THE LEAD'S FIELDS ARE THE RAIL'S OWN RECORDS: a change made there is the page's
// one write, and its editor closes the rail's the same way.
test("the lead's fields are the controls that change them", async () => {
  narrowPage();
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  const lead = document.querySelector(".task-lead") as HTMLElement;
  fireEvent.click(within(lead).getByRole("button", { name: "Change the due date of eng-42" }));
  await settle();
  const box = within(lead).getByLabelText("Due date of ENG-42");
  fireEvent.change(box, { target: { value: "2031-05-01" } });
  fireEvent.submit(box.closest("form")!);
  await settle();
  expect(posted).toEqual([
    { tool: "update_work_item", args: { item: "ENG-42", if_match: 7, due: "2031-05-01" } },
  ]);
});

test("a wide page keeps the rail beside the column, with no lead", async () => {
  narrowPage(1200);
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  expect(document.querySelector(".task-lead")).toBeNull();
  expect(screen.queryByRole("button", { name: "Details" })).toBeNull();
  expect(document.querySelector("aside.task-rail")).not.toBeNull();
  expect(screen.getByText("Reporter")).toBeTruthy();
});

test("the peek keeps its own order at any width", async () => {
  narrowPage();
  mount(<ItemPeek itemKey="ENG-42" />);
  await settle();
  expect(document.querySelector(".task-lead")).toBeNull();
  expect(screen.getByText("Reporter")).toBeTruthy();
});

// ---------------------------------------------------------------------------
// The two frames of one task
// ---------------------------------------------------------------------------

// A PEEK RESOLVES ITS OWN PEOPLE: the frame mounts it knowing nothing about an
// org chart, and a peek that waited to be handed a resolver drew every handle
// raw — the set-by lines included.
test("the peek names a person, exactly as the page does", async () => {
  const { container } = mount(<ItemPeek itemKey="ENG-42" />, {
    answers: {
      work_item: detail({
        task: task({ assignee: "ada" }),
        history: [
          {
            id: "h-1",
            kind: "status",
            actor: "ada",
            actor_kind: "agent",
            at: "2031-04-16T09:00:00Z",
            log_seq: 1,
            fields: { status: { from: "todo", to: "in_progress" } },
          },
        ],
      }),
    },
  });
  await settle();
  expect(screen.getAllByText("Ada Okonkwo").length).toBeGreaterThan(0);
  const setBy = [...container.querySelectorAll(".crewlet-property-list__set-by")].map(
    (el) => el.textContent ?? "",
  );
  expect(setBy.length).toBeGreaterThan(0);
  expect(setBy.every((line) => line.includes("Ada Okonkwo"))).toBe(true);
});

// AN OPERATOR IS A PERSON, AND IS DRAWN AS ONE: the reporter a token filed as
// is in no chart, and takes the kind its writes carry.
test("an operator reporter is drawn with a person's circle", async () => {
  const { container } = mount(<ItemPeek itemKey="ENG-42" />, {
    answers: {
      work_item: detail({
        task: task({ assignee: "ada", reporter: "founder" }),
        history: [
          {
            id: "h-1",
            kind: "created",
            actor: "founder",
            actor_kind: "operator",
            at: "2031-04-16T09:00:00Z",
            log_seq: 1,
          },
        ],
      }),
    },
  });
  await settle();
  const chip = [...container.querySelectorAll("a.seat-chip")].find(
    (a) => a.querySelector(".truncate")?.textContent === "founder",
  );
  expect(chip, "the reporter is drawn as a seat chip").toBeTruthy();
  expect(chip!.querySelector(".crewlet-avatar--human")).not.toBeNull();
});

// ONE PERSON, ONE NAME ON ONE PAGE. A person the directory binds to a seat
// files AS that seat (`iam.ActorFor`): the reporter and every set-by line name
// the seat the record names, and the credential they wrote through rides
// beside it rather than standing in for them. And the create itself draws no
// set-by line: the Reporter row already says who filed it.
test("a task a bound person filed names them in the reporter and set-by lines", async () => {
  const { container } = mount(<ItemPeek itemKey="ENG-42" />, {
    answers: {
      work_item: detail({
        task: task({ reporter: "jane", priority: "high", assignee: "ada" }),
        history: [
          {
            id: "h-2",
            kind: "fields",
            actor: "jane",
            actor_kind: "human",
            operator_id: "session:s-1",
            at: "2031-04-16T10:00:00Z",
            log_seq: 2,
            fields: { priority: { from: "normal", to: "high" } },
          },
          {
            id: "h-1",
            kind: "created",
            actor: "jane",
            actor_kind: "human",
            operator_id: "session:s-1",
            at: "2031-04-16T09:00:00Z",
            log_seq: 1,
            fields: { assignee: { from: "", to: "ada" }, reporter: { from: "", to: "jane" } },
          },
        ],
      }),
    },
  });
  await settle();
  const reporter = rowValue("Reporter");
  expect(reporter.textContent).toContain("Jane Founder");
  expect(reporter.textContent).not.toContain("session:s-1");
  const lines = [...container.querySelectorAll(".crewlet-property-list__set-by")].map(
    (el) => el.textContent ?? "",
  );
  expect(lines).toHaveLength(1);
  expect(lines[0]).toContain("set by Jane Founder");
  expect(rowValue("Priority").querySelector(".crewlet-property-list__set-by")).not.toBeNull();
});

// THE PEEK STATES EACH PROPERTY ONCE: its header is the identity and the state
// marks, and every field is the rail's, in the same column.
test("the peek states each property once", async () => {
  const { container } = mount(<ItemPeek itemKey="ENG-42" />);
  await settle();
  expect(container.querySelector(".crewlet-fact-line")).toBeNull();
  expect(screen.getAllByText("Status")).toHaveLength(1);
  expect(screen.getByText("ENG-42")).toBeTruthy();
});

// THE RAIL'S BODY IS KEYED ON ITS SUBJECT: `[` and `]` move the peek from task
// A to task B, and a different object is a different mount.
test("moving the rail to another task mounts a new body", async () => {
  // THE PEEK'S BODY IS A LAZY CHUNK, and its code is in before the case: what
  // this holds is the remount, not a cold `import()`, which a mount that is
  // not awaited under act cannot wait out (React says so in the console).
  // The loading path is `app/lazy.test.tsx`'s.
  await loadChunk("worklet");
  location.hash = `#/worklet?peek=${refToken({ kind: "item", id: "ENG-42" })}`;
  const { container } = mount(
    <PeekNeighbours>
      <PeekHost />
    </PeekNeighbours>,
  );
  // ITS OWN READS ANSWER before the head is drawn, so it is waited for.
  await waitFor(() => expect(container.querySelector(".crewlet-object-header")).toBeTruthy());
  const before = container.querySelector(".crewlet-object-header");
  location.hash = `#/worklet?peek=${refToken({ kind: "item", id: "ENG-43" })}`;
  await waitFor(() => expect(container.querySelector(".crewlet-object-header")).not.toBe(before));
});

// THE DESCRIPTION IS NOT REBUILT ON EVERY TICK OF THE PAGE'S CLOCK: a reader
// selecting a sentence to copy would lose it within a second.
test("the description keeps its own DOM across a clock tick", async () => {
  // The page's clock ticks on the case's own interval, so the tick is made
  // rather than waited for: one second, exactly once.
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  const { container } = mount(<WorkItemPage id="ENG-42" />, {
    answers: { work_item: detail({ task: task({ body: "the runbook is **here**" }) }) },
  });
  await settle();
  const before = container.querySelector(".task-prose");
  expect(before).toBeTruthy();
  act(() => {
    vi.mocked(Date.now).mockReturnValue(NOW + 1000);
    vi.advanceTimersByTime(1000);
  });
  expect(container.querySelector(".task-prose")).toBe(before);
});

// ---------------------------------------------------------------------------
// A removed task
// ---------------------------------------------------------------------------

// A TASK IN THE TRASH HAS ONE MARK, the note: the chip the flags drew above it
// said "In the trash" a second time.
test("the trash is not one of a task's flags", () => {
  const { container } = render(
    <>
      {itemFlags(
        detail({
          task: task({ removed: { by: "ada", kind: "human", at: "2031-04-15T09:00:00Z" } }),
        }),
      )}
    </>,
  );
  expect(container.textContent ?? "").not.toContain("In the trash");
});

// THE FLAG ON THE PAGE IS THE FLAG ON THE CARD: only open work reads as blocked.
test("a finished task's page carries no Blocked flag, an open one's does", () => {
  const open = render(
    <>{itemFlags(detail({ blocked: true, task: task({ status_group: "active" }) }))}</>,
  );
  expect(open.container.textContent).toContain("Blocked");
  cleanup();
  const finished = render(
    <>{itemFlags(detail({ blocked: true, task: task({ status_group: "done" }) }))}</>,
  );
  expect(finished.container.textContent ?? "").not.toContain("Blocked");
});

// BY NAME, as the feed beside it names every actor: the tombstone's handle and
// kind printed "jane-founder (human)".
test("the removal note names who moved it to the trash, when, and the way back", () => {
  const { container } = render(
    <RemovedNote
      tomb={{ by: "ada", kind: "human", at: "2031-04-15T09:00:00Z" }}
      now={NOW}
      seatName={(h) => ({ ada: "Ada Okonkwo" })[h] ?? h}
    />,
  );
  expect(container.textContent).toMatch(
    /^In the trash\. Moved to the trash by Ada Okonkwo \S.*\. Restore it to change it\.$/,
  );
  expect(container.textContent).not.toContain("(human)");
});

// THE ENGINE FREEZES A TASK IN THE TRASH (no comment, body, field or relation
// of it changes until a restore), so its page offers none of them: every edit
// it drew was one the engine would refuse.
test("a task in the trash reads only: no editor, no comment box, no reply", async () => {
  const removed = { by: "ada", kind: "human", at: "2031-04-15T09:00:00Z" };
  mount(<WorkItemPage id="ENG-42" />, {
    answers: { work_item: detail({ task: task({ removed }) }) },
  });
  await settle();
  expect(screen.getByText(/Moved to the trash by Ada Okonkwo/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Edit the title" })).toBeNull();
  expect(screen.queryByRole("button", { name: /Edit description|Add a description/ })).toBeNull();
  expect(screen.queryByRole("button", { name: "Comment" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Reply" })).toBeNull();
  // AND A LIVE ONE STILL OFFERS THEM, so the case is about the trash.
  cleanup();
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  expect(screen.getByRole("button", { name: "Edit the title" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Comment" })).toBeTruthy();
});

// "CHANGED" GOES BEFORE A FIELD'S DELTA AND NOWHERE ELSE: a removal and a
// restore have nothing to compare, and the row read "changed Removed it".
test("a removal and a restore read as what was done to the task", () => {
  const chrome = { seatName: (h: string) => h };
  expect(changeSentence(record({ kind: "removed" }), task(), chrome).what).toBe(
    "moved it to the trash",
  );
  expect(changeSentence(record({ kind: "restored" }), task(), chrome).what).toBe("restored it");
});

test("a task removed alongside its parent names the parent", () => {
  render(
    <RemovedNote
      tomb={{ by: "ada", kind: "human", at: "2031-04-15T09:00:00Z", removed_with: "ENG-1" }}
      now={NOW}
    />,
  );
  expect(screen.getByText("ENG-1")).toBeTruthy();
});

// ---------------------------------------------------------------------------
// A task whose key another task claimed first
// ---------------------------------------------------------------------------

/**
 * The duplicate of a pair holding one key, as its own page reads it: opened at
 * its id, flagged `key_collision` on the answer, and drawn under the key.
 */
const duplicate = () =>
  detail({
    task: task({
      id: DUPLICATE,
      key: SHARED_KEY,
      title: DUPLICATE_TITLE,
      assignee: "ada",
      checklists: [
        {
          id: "l-1",
          name: "Done when",
          items: [{ id: "i-2", name: "An integration test covers it" }],
        },
      ],
    }),
    key_collision: true,
  });

// A DUPLICATE'S PAGE CHANGES THE DUPLICATE. Two tasks hold `ENG-7`, and the
// engine opens that key on the one that claimed it first. The page is opened
// at the duplicate's id and draws the duplicate, but every write on it went by
// the key: a tick, a watch, a comment and a hand-off landed on the claimant, a
// conditional edit was refused against the claimant's version, and the turns
// it listed were the claimant's. The KEY is still what every sentence says.
test("a duplicate's page writes and reads by its id, and names it by its key", async () => {
  mount(<WorkItemPage id={DUPLICATE} />, { answers: { work_item: duplicate() } });
  await settle();

  fireEvent.click(screen.getByRole("checkbox", { name: "An integration test covers it" }));
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Watch" }));
  await settle();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(`Status of ${SHARED_KEY}`) }));
  fireEvent.click(
    await screen
      .findByRole("menuitemradio", { name: "In review" })
      .catch(() => screen.findByRole("menuitem", { name: "In review" })),
  );
  await settle();
  fireEvent.change(screen.getByRole("textbox", { name: `Comment on ${SHARED_KEY}` }), {
    target: { value: "Seen on the duplicate." },
  });
  fireEvent.click(screen.getByRole("button", { name: /^Comment$/ }));
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Reassign" }));
  const dialog = await screen.findByRole("dialog");
  expect(dialog.textContent).toContain(`Assign ${SHARED_KEY}`);
  pick(within(dialog).getByLabelText("Assignee"), /^SWE/);
  fireEvent.click(within(dialog).getByRole("button", { name: "Assign" }));
  await settle();

  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: DUPLICATE, checklist: { op: "set_done", item: "i-2", done: true } },
    },
    { tool: "update_work_item", args: { item: DUPLICATE, watch: true } },
    { tool: "update_work_item", args: { item: DUPLICATE, if_match: 7, status: "in_review" } },
    { tool: "comment_on_work_item", args: { item: DUPLICATE, body: "Seen on the duplicate." } },
    { tool: "update_work_item", args: { item: DUPLICATE, assignee: "swe", if_match: 7 } },
  ]);
  // AND ITS TURNS ARE ITS OWN, asked by the id the way its history and its
  // comments are.
  const turns = asked.filter((q) => q.kind === "work_item_turns").map((q) => q.params.id);
  expect(turns.length).toBeGreaterThan(0);
  expect(new Set(turns)).toEqual(new Set([DUPLICATE]));
});

// A LOST RACE ON THE DUPLICATE NAMES WHO CHANGED THE DUPLICATE. The note asks
// the task's newest history entry; asked by the key, it named whoever last
// changed the claimant.
test("a race lost on a duplicate's page reads the duplicate's history", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      const tool = decodeURIComponent(String(url).split("/operator/act/")[1] ?? "");
      const body = JSON.parse(init.body as string) as { args: Record<string, unknown> };
      posted.push({ tool, args: body.args });
      return new Response(JSON.stringify({ error: "stale_version", tool, detail: "" }), {
        status: 409,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  mount(<WorkItemPage id={DUPLICATE} />, {
    answers: {
      work_item: duplicate(),
      work_activity: async (params: Record<string, unknown>) => ({
        records:
          params.task === DUPLICATE
            ? [{ id: "h-9", kind: "status_changed", actor: "ada", actor_kind: "agent" }]
            : [{ id: "h-1", kind: "status_changed", actor: "swe", actor_kind: "agent" }],
        complete: true,
      }),
    },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: new RegExp(`Status of ${SHARED_KEY}`) }));
  fireEvent.click(
    await screen
      .findByRole("menuitemradio", { name: "Done" })
      .catch(() => screen.findByRole("menuitem", { name: "Done" })),
  );
  await settle();
  expect(posted.map((p) => p.args.item)).toEqual([DUPLICATE]);
  expect(
    await screen.findByText(
      `${SHARED_KEY} was changed by Ada Okonkwo since you opened it. Look again, then retry.`,
    ),
  ).toBeTruthy();
  expect(asked).toContainEqual({
    kind: "work_activity",
    params: expect.objectContaining({ task: DUPLICATE, limit: 1 }),
  });
  expect(asked.filter((q) => q.kind === "work_activity").map((q) => q.params.task)).not.toContain(
    SHARED_KEY,
  );
});

// LINKING ONE OF A PAIR LINKS THAT ONE. A search finds both tasks under one
// key; keyed on the key they were one radio, and the duplicate was linked by
// a key that names the claimant.
test("linking a task under a shared key links the one chosen", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: { work_search: { hits: collidingHits(), available: true } },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Link a task" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.change(within(dialog).getByLabelText("Find a task"), { target: { value: "ENG-7" } });
  await settle();
  const radios = within(dialog).getAllByRole("radio");
  expect(radios).toHaveLength(2);
  fireEvent.click(radios[1]!);
  expect(radios[1]!.getAttribute("aria-checked")).toBe("true");
  expect(radios[0]!.getAttribute("aria-checked")).toBe("false");
  fireEvent.click(within(dialog).getByRole("button", { name: "Link" }));
  await settle();
  expect(posted).toEqual([
    { tool: "update_work_item", args: { item: "ENG-42", linked: { add: [DUPLICATE] } } },
  ]);
});

test("a task the index has not reached yet is not said to be missing", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: { work_search: { hits: [], available: false, reason: "building" } },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Link a task" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.change(within(dialog).getByLabelText("Find a task"), { target: { value: "ENG-7" } });
  await settle();
  expect(within(dialog).getByText("Still indexing. Try again shortly.")).toBeTruthy();
  expect(within(dialog).queryByText(/No task matches/)).toBeNull();
});

// A LINK IS THE KIND CHOSEN. "Link a task" drew only a plain link, so a task
// could never be said to block or wait on another from the dashboard, though
// the engine serves both as deltas of update_work_item.
test("linking a task as blocking it sends the dependency with its reason", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: { work_search: { hits: collidingHits(), available: true } },
  });
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Link a task" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("combobox", { name: "ENG-42 is" }));
  fireEvent.mouseDown(await screen.findByRole("option", { name: "Blocking" }));
  await settle();
  fireEvent.change(within(dialog).getByLabelText("Find a task"), { target: { value: "ENG-7" } });
  await settle();
  fireEvent.click(within(dialog).getAllByRole("radio")[0]!);
  fireEvent.change(within(dialog).getByLabelText(/^Why/), {
    target: { value: "the release waits on the fix" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Link" }));
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: {
        item: "ENG-42",
        blocking: { add: [SHARED_KEY] },
        dependency_note: "the release waits on the fix",
      },
    },
  ]);
});

// EVERY RELATION COMES OFF THE RAIL, on the end that holds it: a dependency
// from either end through the argument naming that end, a related link drawn
// from the other task on that task, a duplicate cleared. Nothing removed one
// before, so a link made by mistake stayed for good.
test("each relation in the rail is taken off on the end that holds it", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail({
        links: [
          { kind: "waiting_on", other: "t-3", key: "ENG-3", title: "the dependent", derived: true },
          { kind: "linked", other: "t-5", key: "ENG-5", title: "drawn there", derived: true },
          { kind: "duplicates", other: "t-6", key: "ENG-6", title: "the original" },
        ],
      }),
    },
  });
  await settle();
  const relations = screen.getByRole("region", { name: "Relations" });
  fireEvent.click(within(relations).getByRole("button", { name: "Unlink ENG-3" }));
  await settle();
  fireEvent.click(within(relations).getByRole("button", { name: "Unlink ENG-5" }));
  await settle();
  fireEvent.click(within(relations).getByRole("button", { name: "Unlink ENG-6" }));
  await settle();
  expect(posted).toEqual([
    { tool: "update_work_item", args: { item: "ENG-42", blocking: { remove: ["t-3"] } } },
    { tool: "update_work_item", args: { item: "ENG-5", linked: { remove: ["t-1"] } } },
    { tool: "update_work_item", args: { item: "ENG-42", duplicate_of: null } },
  ]);
  expect(await screen.findAllByText("ENG-42 no longer blocks ENG-3")).not.toHaveLength(0);
});

test("a reader who may not change the task is offered no unlink", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    viewer: { ...JANE, acts: [] },
    answers: {
      work_item: detail({
        links: [{ kind: "waiting_on", other: "t-2", key: "ENG-2", title: "the blocker" }],
      }),
    },
  });
  await settle();
  expect(screen.getByText("Waiting on")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Unlink ENG-2" })).toBeNull();
});

// A MISSING TASK IS AN EMPTY STATE WITH A WAY BACK, as a missing project and a
// missing artifact are: it was a full-width grey callout, the one object page
// that said so in a different shape. Mutation: leave not_found to the generic
// callout and the way back is gone.
test("a task that does not exist says so, naming the key, with the way back to Tasks", async () => {
  location.hash = "#/worklet/AB-1";
  mount(<WorkItemPage id="AB-1" />, {
    answers: { work_item: () => Promise.reject(new QueryError("not_found")) },
  });
  await settle();
  expect(screen.getByText("No task called “AB-1”")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Back to Tasks" }).getAttribute("href")).toBe(
    "#/worklet/tasks",
  );
  expect(screen.queryByText("Not found. It may have been removed.")).toBeNull();
});

// A TASK DELETED FOR GOOD WHILE ITS PAGE IS OPEN IS GONE FROM IT. The page read
// a task in the trash, the purge landed, and the next read answered not_found:
// the last reading stood beside the empty state, so the deleted task was drawn
// whole under "No task called", Restore and More included. Mutation: keep the
// last reading through a not_found and the title, Restore and More come back.
test("a task deleted permanently while its page is open leaves only the not-found state", async () => {
  location.hash = "#/worklet/ENG-42";
  let purged = false;
  const trashed = detail({
    task: task({ removed: { by: "ada", kind: "human", at: "2031-04-15T09:00:00Z" } }),
  });
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: () =>
        purged ? Promise.reject(new QueryError("not_found")) : Promise.resolve(trashed),
    },
  });
  await settle();
  expect(screen.getAllByRole("button", { name: "Restore ENG-42" }).length).toBeGreaterThan(0);
  purged = true;
  await act(async () => {
    session.written("tracker", null, []);
  });
  await settle();
  expect(screen.getByText("No task called “ENG-42”")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Restore ENG-42" })).toBeNull();
  expect(screen.queryByRole("button", { name: "More for ENG-42" })).toBeNull();
  expect(screen.queryByText(trashed.task.title)).toBeNull();
});

test("the title open in its editor is the assistant's to read and set, and Save sends what it set", async () => {
  setFramePage({
    screen: "worklet-item",
    title: "Tasks › ENG-42",
    path: ["worklet", "ENG-42"],
    params: {},
    query: {},
  });
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  expect(pageSnapshot()!.context.draft).toBeUndefined();
  fireEvent.click(screen.getByRole("button", { name: "Edit the title" }));
  await settle();
  const open = () => pageSnapshot()!.context;
  expect(open().draft).toMatchObject({
    kind: "client",
    id: "ENG-42",
    revision: "7",
    step: "title",
  });
  expect(
    applyPageAction({
      correlation_id: "c0",
      action: "draft.set",
      payload: { values: { title: " " } },
      source_revision: open().source_revision,
    }),
  ).toMatchObject({ outcome: "invalid", reason: "A task needs a title." });
  act(() => {
    applyPageAction({
      correlation_id: "c1",
      action: "draft.set",
      payload: { values: { title: "Switch ports flap under load" } },
      source_revision: open().source_revision,
    });
  });
  const title = screen.getByRole("textbox", { name: "Title of ENG-42" }) as HTMLInputElement;
  await waitFor(() => expect(title.value).toBe("Switch ports flap under load"));
  // NOTHING IS SENT until the person saves; then the write is theirs.
  expect(posted).toEqual([]);
  fireEvent.submit(title.closest("form")!);
  await settle();
  expect(posted).toEqual([
    {
      tool: "update_work_item",
      args: { item: "ENG-42", if_match: 7, title: "Switch ports flap under load" },
    },
  ]);
});

// THE TITLE AND THE DESCRIPTION OPEN TOGETHER ARE ONE DRAFT. The page context
// carries one draft, the newest declared, and each editor declared its own, so
// the one typed in last was the only one the assistant could read, and a
// change it prepared for the other landed nowhere. Mutation: declare a draft
// per editor again, and the title's field is gone once the description moves.
test("the title and the description open together are one draft, each set through its own editor", async () => {
  setFramePage({
    screen: "worklet-item",
    title: "Tasks › ENG-42",
    path: ["worklet", "ENG-42"],
    params: {},
    query: {},
  });
  mount(<WorkItemPage id="ENG-42" />);
  await settle();
  fireEvent.click(screen.getByRole("button", { name: "Edit the title" }));
  await settle();
  fireEvent.click(screen.getByRole("button", { name: /description$/i }));
  await settle();
  const title = screen.getByRole("textbox", { name: "Title of ENG-42" }) as HTMLInputElement;
  const body = screen.getByRole("textbox", {
    name: "Description of ENG-42",
  }) as HTMLTextAreaElement;
  fireEvent.change(title, { target: { value: "Switch ports flap" } });
  fireEvent.change(body, { target: { value: "Seen on rack 4." } });
  await settle();

  const open = () => pageSnapshot()!.context;
  expect(open().draft).toMatchObject({
    kind: "client",
    id: "ENG-42",
    revision: "7",
    step: "description",
    fields: [
      { path: "title", label: "Title", value: "Switch ports flap", editable: true },
      { path: "description", label: "Description", value: "Seen on rack 4.", editable: true },
    ],
  });
  const setDraft = (values: Record<string, string>) =>
    applyPageAction({
      correlation_id: `c-${Object.keys(values).join("-")}`,
      action: "draft.set",
      payload: { values },
      source_revision: open().action_revisions?.["draft.set"] ?? open().source_revision,
    });
  act(() => {
    setDraft({ title: "Switch ports flap under load" });
  });
  await waitFor(() => expect(title.value).toBe("Switch ports flap under load"));
  expect(body.value).toBe("Seen on rack 4.");
  act(() => {
    setDraft({ description: "Seen on racks 4 and 5." });
  });
  await waitFor(() => expect(body.value).toBe("Seen on racks 4 and 5."));
  expect(title.value).toBe("Switch ports flap under load");
  // EACH IN ITS OWN WORDS, and nothing sent until the person saves.
  expect(setDraft({ title: " " })).toMatchObject({
    outcome: "invalid",
    reason: "A task needs a title.",
  });
  expect(posted).toEqual([]);
});

// ---------------------------------------------------------------------------
// The Changes tab
// ---------------------------------------------------------------------------

/** The company hosting code, so a task asks whether a change carries it out. */
const CODE_ORG = {
  ...ORG,
  services: { tracker: "worklet", knowledge: "doclet", chat: "chatlet", code: "gitlet" },
};

/** Answers `/query/code_changes` with `changes`, recording each ask. */
function serveChanges(changes: unknown[]): URL[] {
  return serveChangePages(() => ({ changes }));
}

/**
 * Answers `/query/code_changes` with the page `page` gives for each ask — its
 * `changes` and `next` — recording each ask.
 */
function serveChangePages(page: (url: URL) => { changes?: unknown[]; next?: string }): URL[] {
  const codeAsks: URL[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://localhost");
      if (url.pathname === "/query/code_changes") codeAsks.push(url);
      const position = { stream: "CREWLET_CODE_LOG", generation: 1, seq: 3 };
      return new Response(JSON.stringify({ ...page(url), position, level: "session" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }),
  );
  return codeAsks;
}

// THE PROBE KEEPS A ROW, IT DOES NOT READ ONE: a change of a repository the
// reader may not read is dropped after the engine reads it, so an empty page
// with `next` is no answer — and a listing that ENDS empty past it is. Here
// the second page ends the listing with nothing kept, and the task carries no
// strip. Mutation: decide on the first page alone, and the strip is drawn
// over a listing that holds nothing for this reader.
test("a task whose listing ends empty past a page that kept nothing draws no Changes tab", async () => {
  const codeAsks = serveChangePages((url) =>
    url.searchParams.get("cursor") === "past-deleted" ? {} : { next: "past-deleted" },
  );
  mount(<WorkItemPage id="ENG-42" />, { org: CODE_ORG });
  await waitFor(() =>
    expect(codeAsks.some((u) => u.searchParams.get("cursor") === "past-deleted")).toBe(true),
  );
  await settle();
  expect(screen.queryByRole("tab", { name: "Changes" })).toBeNull();
});

// AND ONE STOPPED AT ITS BOUND WITH `next` STILL SET MAY HAVE ONE: the strip
// is drawn, and the tab's own listing pages to it. Mutation: decide on the
// rows kept alone, and a task whose newest change sits in a deleted
// repository loses the tab over its readable older ones.
test("a task whose probe stops at its bound with next still set has a Changes tab", async () => {
  let n = 0;
  serveChangePages(() => ({ next: `c${String(++n)}` }));
  mount(<WorkItemPage id="ENG-42" />, { org: CODE_ORG });
  expect(await screen.findByRole("tab", { name: "Changes" })).toBeTruthy();
});

// A TASK NO CHANGE NAMES CARRIES NO STRIP: the page asks the engine for one
// change naming the task by `native:<id>`, and draws no tab that would always
// say nothing. Mutation: draw the strip before a change is found, or ask by
// the key rather than the id, and this fails.
test("a task no change names draws no Changes tab, after asking by its id", async () => {
  const codeAsks = serveChanges([]);
  mount(<WorkItemPage id="ENG-42" />, { org: CODE_ORG });
  await waitFor(() => expect(codeAsks.length).toBeGreaterThan(0));
  await settle();
  expect(codeAsks[0]!.searchParams.get("work")).toBe("native:t-1");
  expect(codeAsks[0]!.searchParams.get("limit")).toBe("1");
  expect(codeAsks[0]!.searchParams.has("state")).toBe(false);
  expect(screen.queryByRole("tab", { name: "Changes" })).toBeNull();
});

/** A change carrying the task out, as `code_changes` lists one. */
const CARRYING_CHANGE = {
  id: "c1",
  repo_id: "r1",
  number: 42,
  title: "Fix the login race",
  state: "merged",
  source_ref: "refs/heads/fix",
  target_ref: "refs/heads/main",
  head: "0123456789abcdef0123456789abcdef01234567",
  revision: 1,
  owner: "swe",
  owner_kind: "agent",
  opened_at: "2026-10-27T10:00:00Z",
  opened_position: { stream: "CREWLET_CODE_LOG", generation: 1, seq: 3 },
  version: 1,
  position: { stream: "CREWLET_CODE_LOG", generation: 1, seq: 3 },
  repo: "web",
  ref: "web!42",
  access: "write",
};

// A TASK A CHANGE CARRIES OUT HAS A CHANGES TAB, listing every change of the
// item as Gitlet's rows, without the item itself, whatever its state, so the listing names the
// task and no state (a work listing that names none lists every one, and the
// engine refuses the dashboard's "all"). Mutation: never draw the strip, list
// the tab's changes by anything but the task, or name a state, and this
// fails.
test("a task a change names has a Changes tab listing the task's changes", async () => {
  const codeAsks = serveChanges([CARRYING_CHANGE]);
  mount(<WorkItemPage id="ENG-42" />, { org: CODE_ORG });
  const tab = await screen.findByRole("tab", { name: "Changes" });
  fireEvent.click(tab);
  const list = await screen.findByRole("list", { name: "Changes" });
  expect(within(list).getByRole("link", { name: "Fix the login race" })).toBeTruthy();
  expect(within(list).getByText("web!42")).toBeTruthy();
  expect(list.querySelector(".code-change-work")).toBeNull();
  // THE TAB'S OWN LISTING, beside the one-row probe that found the change.
  const listing = codeAsks.filter((u) => u.searchParams.get("limit") !== "1");
  expect(listing.length).toBeGreaterThan(0);
  for (const u of listing) {
    expect(u.searchParams.get("work")).toBe("native:t-1");
    expect(u.searchParams.has("state")).toBe(false);
    expect(u.searchParams.get("cards")).toBe("true");
  }
});

// A READER WITHOUT GITLET IS ASKED NO CHANGE (ADR-0110): the engine refuses
// the listing to them before it reads anything, so the task keeps its one
// tab, as it does where no change names it, and an address naming the Changes
// tab lands on the task. Mutation: probe whatever the reader holds, and the
// listing is asked and the strip drawn over a change the engine refuses them.
test("a reader without Gitlet is asked no change, and the task draws no Changes tab", async () => {
  const codeAsks = serveChanges([CARRYING_CHANGE]);
  location.hash = "#/worklet/ENG-42?tab=changes";
  mount(<WorkItemPage id="ENG-42" />, {
    org: CODE_ORG,
    viewer: { ...JANE, grants: ["worklet", "doclet"] },
  });
  expect(await screen.findByRole("heading", { name: "Fix the login race" })).toBeTruthy();
  await settled(
    () => asked.length,
    () => codeAsks.length,
  );
  expect(codeAsks).toEqual([]);
  expect(screen.queryByRole("tab", { name: "Changes" })).toBeNull();
  expect(screen.queryByRole("list", { name: "Changes" })).toBeNull();
});

// AN ASK NOBODY HAS ANSWERED SAYS WHAT IT ASKS FOR, and its card offers one
// Reply: "Answered in words" under an open question read as though it had
// been answered, and the answer's own button was a second "Reply" beside the
// comment's, which says something without answering.
test("an open ask in words reads as waiting for its answer, with one Reply and one Answer", async () => {
  const words = {
    id: "c-9",
    task: "t-1",
    author: "ada",
    author_kind: "agent" as const,
    body: "Which vendor should we use?",
    created_at: "2031-04-12T09:00:00Z",
    ask: "jane",
  };
  mount(<WorkItemPage id="ENG-42" />, {
    answers: {
      work_item: detail({ comments: [words] }),
      work_comments: { comments: [words] },
    },
  });
  await settle();
  const card = screen.getAllByText("Which vendor should we use?")[0]!.closest("article")!;
  expect(within(card).getByText("Asks for a written answer")).toBeTruthy();
  expect(card.textContent).not.toContain("Answered in words");
  expect(within(card).getAllByRole("button", { name: "Reply" })).toHaveLength(1);
  expect(within(card).getByRole("button", { name: "Answer" })).toBeTruthy();
});

// THE DESCRIPTION'S HEADINGS NEST UNDER A SECTION: "## Context" renders an h3,
// which stood straight under the title's h1 (axe heading-order) before the
// Activity section's h2.
test("the description's headings sit under a section heading of the page", async () => {
  mount(<WorkItemPage id="ENG-42" />, {
    answers: { work_item: detail({ task: task({ body: "## Context\n\nWhy this matters." }) }) },
  });
  await settle();
  const levels = [...document.querySelectorAll("h1, h2, h3, h4")].map((h) => Number(h.tagName[1]));
  for (let i = 1; i < levels.length; i++) {
    expect(
      levels[i]! - levels[i - 1]!,
      `heading ${i} jumps from h${levels[i - 1]}`,
    ).toBeLessThanOrEqual(1);
  }
  expect(screen.getByRole("heading", { level: 2, name: "Description" })).toBeTruthy();
});
