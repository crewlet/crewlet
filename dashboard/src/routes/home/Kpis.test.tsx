/**
 * Home's figures, all five or the few a board's Figure widget names.
 *
 * The row's columns are its figures' (`data-count`), so a figure drawn on its
 * own fills its cell rather than a fifth of it, and a lone figure's row is
 * named by that figure rather than as the whole company at a glance.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

import { KPI_IDS, KPI_LABELS, Kpis, type KpiId } from "./Kpis.tsx";
import { crewOf, rangeOf, DEFAULT_RANGE, type Waiting } from "./model.ts";
import { PARTIAL_FIGURE } from "./board/kit.tsx";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import type { QueryResult } from "~/lib/useQuery.ts";
import type { ViewerState } from "~/lib/viewer.ts";
import { LiveSocket, Store, type WorkFlowAnswer } from "~/protocol/index.ts";

afterEach(cleanup);

/** A question that has not answered yet: each tile draws its label and waits. */
function pending<T>(): QueryResult<T> {
  return { data: null, loading: true, error: null, refusal: null, refetch: () => {} };
}

/** An admin bound to a seat, with the whole state a screen reads. */
const VIEWER: ViewerState = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet", "doclet"],
  admin: true,
  worklet: true,
  doclet: true,
  chatlet: true,
  gitlet: true,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  acts: [],
  kind: "human",
  project: "",
  unbound: false,
  anonymous: false,
  loading: false,
  asking: false,
  failed: null,
  failedRefusal: null,
  configWriter: true,
  configManagedBy: [],
  assistant: "no_model",
  assistantModel: null,
  assistantReadsImages: false,
  assistantCanAssign: false,
  chatVendor: null,
  trackerVendor: null,
  knowledgeVendor: null,
};

function draw(
  figures?: readonly KpiId[],
  over: {
    waiting?: Waiting | null;
    flow?: QueryResult<WorkFlowAnswer>;
    crew?: ReturnType<typeof crewOf> | null;
    range?: string;
  } = {},
) {
  const store = new Store();
  const socket = new LiveSocket(store);
  render(
    <Router>
      <ClientContext.Provider value={{ store, socket }}>
        <Kpis
          {...(figures ? { figures } : {})}
          range={rangeOf(over.range ?? DEFAULT_RANGE)}
          crew={over.crew === undefined ? crewOf([]) : over.crew}
          viewer={VIEWER}
          waiting={over.waiting ?? null}
          waitingError={null}
          flow={over.flow ?? pending()}
          spend={pending()}
          now={Date.parse("2026-09-22T09:00:00Z")}
        />
      </ClientContext.Provider>
    </Router>,
  );
}

/** Each tile's label, in the order the row draws them. */
const labels = () =>
  [...document.querySelectorAll(".home-kpis > .crewlet-statcard")].map(
    (tile) => tile.textContent ?? "",
  );

test("all five figures by default, in the row's order, named as the company at a glance", () => {
  draw();
  const row = screen.getByRole("region", { name: "The company at a glance" });
  expect(row.getAttribute("data-count")).toBe("5");
  const drawn = labels();
  expect(drawn).toHaveLength(KPI_IDS.length);
  KPI_IDS.forEach((id, i) => expect(drawn[i]).toContain(KPI_LABELS[id]));
});

test("only the figures named, in the order named", () => {
  draw(["tokens", "agents"]);
  const row = screen.getByRole("region", { name: "The company at a glance" });
  expect(row.getAttribute("data-count")).toBe("2");
  const drawn = labels();
  expect(drawn).toHaveLength(2);
  expect(drawn[0]).toContain(KPI_LABELS.tokens);
  expect(drawn[1]).toContain(KPI_LABELS.agents);
});

test("a figure on its own is named by that figure and fills its row", () => {
  draw(["waiting"]);
  const row = screen.getByRole("region", { name: KPI_LABELS.waiting });
  expect(row.getAttribute("data-count")).toBe("1");
  expect(labels()).toHaveLength(1);
});

/** A flow answer over a quiet fortnight, saying whether it accounted for everything. */
function flowAnswer(complete: boolean): QueryResult<WorkFlowAnswer> {
  const day = (i: number) => new Date(Date.parse("2026-09-09T00:00:00Z") + i * 86_400_000);
  const points = Array.from({ length: 14 }, (_, i) => ({
    window: day(i).toISOString().slice(0, 10),
    start: day(i).toISOString(),
    end: day(i + 1).toISOString(),
    not_started: 0,
    active: 0,
    done: 0,
    closed: 0,
    completed: 0,
  }));
  return {
    data: {
      bucket: "day",
      points,
      now: { not_started: 0, active: 0, blocked: 0, overdue: 0 },
      blocked_history: false,
      complete,
    },
    loading: false,
    error: null,
    refusal: null,
    refetch: () => {},
  };
}

// A FIGURE OVER AN ANSWER THAT COULD NOT ACCOUNT FOR EVERYTHING says so on
// its second line.
test.each([
  ["waiting", { waiting: { count: 0, floor: false, oldestAt: null, partial: true } }],
  ["progress", { flow: flowAnswer(false) }],
  ["completed", { flow: flowAnswer(false) }],
] as const)("the %s figure says it may be incomplete", (figure, over) => {
  draw([figure], over);
  const tile = document.querySelector(".home-kpis > .crewlet-statcard")!;
  expect(tile.textContent).toContain(PARTIAL_FIGURE);
});

// THE AGENTS FIGURE WAITS FOR THE FIRST STATE: before it there are no rows to
// count, and the tile said "0 / 0" about a company with seats.
test("the agents figure is loading before the first state, and counts once it arrives", () => {
  draw(["agents"], { crew: null });
  const tile = document.querySelector(".home-kpis > .crewlet-statcard")!;
  expect(tile.textContent).not.toContain("/ 0");
  expect(tile.getAttribute("aria-busy")).toBe("true");
  cleanup();
  draw(["agents"], { crew: crewOf([]) });
  expect(document.querySelector(".home-kpis > .crewlet-statcard")!.textContent).toContain("/ 0");
});

test("a figure over a whole answer makes its claim", () => {
  draw(["waiting"], { waiting: { count: 0, floor: false, oldestAt: null, partial: false } });
  const tile = document.querySelector(".home-kpis > .crewlet-statcard")!;
  expect(tile.querySelector(".crewlet-statcard__number")?.textContent).toBe("0");
  expect(tile.textContent).not.toContain(PARTIAL_FIGURE);
  cleanup();
  draw(["progress"], { flow: flowAnswer(true) });
  expect(document.body.textContent).not.toContain(PARTIAL_FIGURE);
});

// NO LINE OPENS ON A DOT: the separator ends the part before it, so where the
// line wraps between two parts it breaks after the dot. Carried at the start
// of the next part, a wrapped subline read "+34 vs last week" over "· 7
// blocked · 11 overdue".
test("a figure's parts carry their separator at their end, never at their start", () => {
  const flow = flowAnswer(true);
  flow.data!.now = { not_started: 0, active: 3, blocked: 7, overdue: 11 };
  draw(["progress"], { flow });
  const parts = [...document.querySelectorAll(".home-kpi-part")].map((p) => p.textContent ?? "");
  expect(parts.length).toBeGreaterThan(1);
  for (const part of parts) expect(part.startsWith("·"), part).toBe(false);
  expect(parts.slice(0, -1).every((part) => part.endsWith(" ·"))).toBe(true);
});

// TASKS IN PROGRESS COMPARE AGAINST THE RANGE'S OWN LENGTH AGO: a fixed week
// said "vs last week" whatever the picker chose.
test("the tasks in progress compare against the count the range's length ago", () => {
  const points = Array.from({ length: 60 }, (_, i) => ({
    window: `w${i}`,
    start: new Date(Date.parse("2026-07-25T00:00:00Z") + i * 86_400_000).toISOString(),
    end: new Date(Date.parse("2026-07-26T00:00:00Z") + i * 86_400_000).toISOString(),
    not_started: 0,
    // 10 a day until the last month, 4 since.
    active: i < 30 ? 10 : 4,
    done: 0,
    closed: 0,
    completed: 0,
  }));
  const flow: QueryResult<WorkFlowAnswer> = {
    data: {
      bucket: "day",
      points,
      now: { not_started: 0, active: 4, blocked: 0, overdue: 0 },
      blocked_history: false,
      complete: true,
    },
    loading: false,
    error: null,
    refusal: null,
    refetch: () => {},
  };
  draw(["progress"], { flow, range: "30d" });
  expect(labels()[0]).toContain("vs 30 days ago");
  expect(labels()[0]).toContain("−6");
  cleanup();
  draw(["progress"], { flow, range: "7d" });
  expect(labels()[0]).toContain("vs 7 days ago");
  expect(labels()[0]).not.toContain("−6");
});
