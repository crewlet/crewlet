/**
 * Where one trace sends a reader next, and what it says it is missing.
 *
 * A trace is every event sharing one id, assembled from every data node's store
 * at read time — so its page answers two questions beyond the spans it draws:
 * where the same events are in the log, and whether a node's share of the
 * chain is absent.
 */

import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { TraceScreen } from "./Trace.tsx";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import {
  drawnRef,
  expectNamedLinks,
  namedAnswer,
  NAMED_LINE,
  NAMED_REFS,
} from "~/test/namedRefs.tsx";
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
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

const TRACE = "4bf92f3577b34da6a3ce929d0e0e4736";

/** An admin, whose screen a trace is. */
const ADMIN = { login: "founder", owner: "jane", grants: ["admin"] };

async function mount(answer: Record<string, unknown>, viewer: unknown = ADMIN) {
  location.hash = `#/live/traces/${TRACE}`;
  const store = new Store();
  const socket = new LiveSocket(store);
  const asked: string[] = [];
  (
    socket as unknown as {
      query: (what: string, p: Record<string, unknown>) => Promise<unknown>;
    }
  ).query = (what, p) => {
    asked.push(what);
    if (what === "references") return Promise.resolve(namedAnswer(p));
    return Promise.resolve(what === "trace" ? answer : what === "viewer" ? viewer : {});
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <TraceScreen traceId={TRACE} />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
  return { asked };
}

// A TRACE IS ADMIN'S: every event a piece of work caused, which the engine
// answers an admin alone. Its address sits under Live's overview, so the
// screen draws the lock itself, and asks nothing. Mutation: drop the screen's
// own lock and the trace is asked for a reader the engine refuses.
test("a reader without Admin is shown the lock, and the trace is never asked", async () => {
  const { asked } = await mount({}, { login: "erin", owner: "erin", grants: ["worklet"] });
  expect(await screen.findByText("You need Admin access")).toBeDefined();
  expect(asked).not.toContain("trace");
});

const span = {
  id: "e-1",
  type: "agent_turn_started",
  timestamp: "2026-09-13T10:00:00Z",
  source: "engine",
  actor: "CEO",
  summary: "CEO started a turn",
  category: "system",
  trace_id: TRACE,
  span_id: "s-1",
  parent_span_id: "",
  topic: "",
};

// "IN THE LOG" IS THE LOG NARROWED TO THIS TRACE.
//
// It carried the trace id as the log's TEXT search, which matches no summary
// the engine writes, so it opened on an empty log. The engine filters by the
// trace id every event carries (`trace_id`), and the log names it `trace=`. The
// address names the log's whole window too: naming none, it opened on the
// window its reader last chose, and an older trace showed nothing.
//
// Mutation: send the id as `q` again, and the address has no `trace=`; drop
// the window, and it names none.
test("in the log opens the event log narrowed to this trace", async () => {
  await mount({ trace_id: TRACE, events: [span], truncated: false });
  fireEvent.click(screen.getByRole("button", { name: "In the log" }));
  expect(location.hash).toBe(`#/live/events?trace=${TRACE}&window=30d`);
});

// AN EVENT'S LINE NAMES WHAT IT IS ABOUT, and the trace draws each as a marked
// link to its page the reader may open, and what is gone as its marked words.
test("a trace's events link what their lines name", async () => {
  await mount({
    trace_id: TRACE,
    events: [{ ...span, summary: `CEO was ${NAMED_LINE}`, refs: NAMED_REFS }],
    truncated: false,
  });
  await waitFor(() => expect(drawnRef(document.body, "ENG-287").tagName).toBe("A"));
  expectNamedLinks(document.body);
});

// A NODE THAT DID NOT ANSWER IS A GAP IN THE CHAIN, and says so — a trace
// shown short with no note reads as a causal chain that simply ends.
test("a trace missing a node names it", async () => {
  await mount({
    trace_id: TRACE,
    events: [span],
    truncated: false,
    coverage: {
      nodes: [
        { id: "node-a", answered: true, error: "" },
        { id: "node-b", answered: false, error: "no answer inside the read budget" },
      ],
      complete: false,
    },
  });
  expect(screen.getByText("This trace is missing 1 node")).toBeTruthy();
  expect(screen.getByText("What it published is not here.")).toBeTruthy();
  expect(screen.getByText("node-b")).toBeTruthy();
});

function ev(
  id: string,
  at: string,
  spanId: string,
  parent: string,
  summary: string,
  failed = false,
): Record<string, unknown> {
  return {
    ...span,
    id,
    timestamp: `2026-09-13T10:00:${at}Z`,
    span_id: spanId,
    parent_span_id: parent,
    summary,
    actor: "Agent PM",
    failed,
  };
}

// ONE ROW PER EVENT, NESTED BY SPAN. Every event of a phase carries that
// phase's span id, and the arranger keyed its tree on `span_id` as though a
// span were one event: it kept the last event per span, and pushed that node
// into its parent once per event — so a 25-event trace drew 344 rows, the same
// few repeated, and both failures the header counted were never drawn.
//
// Mutation: key the tree by span id with one node per span (as it was), and
// the rows repeat the phase's last event while the failure disappears.
test("every event is one row, and the failed one is drawn and marked", async () => {
  const events = [
    ev("e-1", "00", "root", "", "Scheduled sweep fired"),
    ev("e-2", "01", "turn", "root", "Agent PM started a turn"),
    ev("e-3", "02", "phase", "turn", "Agent PM searched knowledge"),
    ev("e-4", "03", "phase", "turn", "Agent PM execute → blocked"),
    ev("e-5", "04", "phase", "turn", "guard stall tripped", true),
    ev("e-6", "05", "turn", "root", "Agent PM completed turn"),
  ];
  await mount({ trace_id: TRACE, events, truncated: false });
  const rows = document.querySelectorAll<HTMLElement>('[role="row"][data-tree-id]');
  expect(rows).toHaveLength(events.length);
  expect(
    [...rows].map((r) => r.querySelector("a.crewlet-tree-grid__row-link")?.getAttribute("href")),
  ).toEqual(events.map((e) => `#/live/events/${e.id as string}`));
  // THE ROW, not the header: the opening event's sentence is also the title.
  const row = (text: string) =>
    screen
      .getAllByText(text)
      .map((el) => el.closest<HTMLElement>('[role="row"][data-tree-id]'))
      .find(Boolean)!;
  const failed = row("guard stall tripped");
  expect(failed.dataset.failed).toBe("true");
  expect(failed.querySelector('[aria-label="failed"]')).toBeTruthy();
  // THE NESTING IS THE SPAN'S: the phase's events sit under the turn's.
  const level = (text: string) => row(text).getAttribute("aria-level");
  expect(level("Scheduled sweep fired")).toBe("1");
  expect(level("Agent PM completed turn")).toBe("2");
  expect(level("guard stall tripped")).toBe("3");
});

// A PARENT CHAIN THAT LOOPS HIDES NOTHING: every span still reaches a row.
test("a looping parent chain still draws every event", async () => {
  const events = [ev("e-1", "00", "a", "b", "first"), ev("e-2", "01", "b", "a", "second")];
  await mount({ trace_id: TRACE, events, truncated: false });
  expect(document.querySelectorAll('[role="row"][data-tree-id]')).toHaveLength(2);
});

// A PHONE'S ROW HAS NO LANE. The grid draws a row as two lines of words there,
// and the lane, squeezed between the actor and the time on the second, kept
// its mark and lost its rail: a stray bar that placed nothing. At a desk's
// width the lane stays.
//
// Mutation: draw the lane whatever the width.
test("a trace's lane is drawn at a desk's width and left out on a phone", async () => {
  const events = [
    ev("e-1", "00", "root", "", "Scheduled sweep fired"),
    ev("e-2", "05", "turn", "root", "Agent PM completed turn"),
  ];
  const desk = installWindow(1440);
  try {
    await mount({ trace_id: TRACE, events, truncated: false });
    expect(document.querySelectorAll(".trace-lane")).toHaveLength(events.length);
  } finally {
    cleanup();
    desk.restore();
  }
  const phone = installWindow(390);
  try {
    await mount({ trace_id: TRACE, events, truncated: false });
    expect(screen.getByText("Agent PM completed turn")).toBeTruthy();
    expect(document.querySelectorAll(".trace-lane")).toHaveLength(0);
  } finally {
    phone.restore();
  }
});
