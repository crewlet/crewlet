/**
 * The page's history, filed by day on the reader's calendar, and what a row
 * says of the turn in it.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { grouped, groupOf, useHistory, type HistoryRow } from "./history.ts";
import { rowState } from "./AskPage.tsx";
import { EMPTY, stoppable, type ConversationView, type TurnView } from "./turn.ts";

const NOON = Date.parse("2026-11-19T12:00:00Z");
const DAY = 86_400_000;

beforeEach(() => {
  vi.stubEnv("TZ", "UTC");
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllEnvs();
  vi.unstubAllGlobals();
});

const row = (id: string, ago: number, state?: string): HistoryRow =>
  ({
    id,
    title: id,
    created_at: new Date(NOON - ago).toISOString(),
    updated_at: new Date(NOON - ago).toISOString(),
    last_activity_at: new Date(NOON - ago).toISOString(),
    ...(state ? { last_turn_state: state } : {}),
  }) as HistoryRow;

// A DAY IS THE READER'S CALENDAR DAY, never a 24-hour window: a conversation
// used late yesterday evening is Yesterday at noon today, not Today.
test("a conversation is filed under the calendar day it was last used", () => {
  expect(groupOf(new Date(NOON - 60_000).toISOString(), NOON)).toBe("Today");
  expect(groupOf(new Date(NOON - 12.5 * 3_600_000).toISOString(), NOON)).toBe("Yesterday");
  expect(groupOf(new Date(NOON - 2 * DAY).toISOString(), NOON)).toBe("Previous 7 days");
  expect(groupOf(new Date(NOON - 7 * DAY).toISOString(), NOON)).toBe("Previous 7 days");
  expect(groupOf(new Date(NOON - 8 * DAY).toISOString(), NOON)).toBe("Older");
});

test("the groups keep the list's order and leave out a day with nothing in it", () => {
  const groups = grouped([row("a", 60_000), row("b", 3 * DAY), row("c", 4 * DAY)], NOON);
  expect(groups.map((g) => [g.group, g.rows.map((r) => r.id)])).toEqual([
    ["Today", ["a"]],
    ["Previous 7 days", ["b", "c"]],
  ]);
});

const turn = (phase: TurnView["phase"]) => ({ id: "t", phase }) as unknown as TurnView;
const viewOf = (id: string, turns: TurnView[]): ConversationView => ({ ...EMPTY, id, turns });

// THE OPEN CONVERSATION'S ROW IS READ OFF THE STREAM, which is newer than the
// list's last read; every other row off the list.
test("a row says a turn answers or waits on the reader, the open one from its stream", () => {
  const open = viewOf("a", [turn("working")]);
  expect(rowState(row("a", 0, "completed"), open)).toBe("Answering");
  expect(rowState(row("a", 0, "running"), viewOf("a", [turn("completed")]))).toBeNull();
  expect(rowState(row("a", 0), viewOf("a", [turn("awaiting_approval")]))).toBe("Waiting for you");
  expect(rowState(row("b", 0, "running"), open)).toBe("Answering");
  expect(rowState(row("b", 0, "waiting_for_approval"), open)).toBe("Waiting for you");
  expect(rowState(row("b", 0, "completed"), open)).toBeNull();
});

// A BROWSER RUN'S ROW READS ONE STATE until it ends: the open one from its
// stream, every other from the engine's word that its newest turn is one,
// never the approval wait its parks are recorded as. Mutation: read a parked
// browser run's row from its wire state, and this fails.
test("a browser run's row says it works in the browser, parked or running", () => {
  const browsing = { ...turn("browsing"), steps: [] } as unknown as TurnView;
  expect(rowState(row("a", 0), viewOf("a", [browsing]))).toBe("Working in your browser");
  const parked = { ...row("b", 0, "waiting_for_approval"), last_turn_browsing: true };
  expect(rowState(parked, viewOf("a", [turn("working")]))).toBe("Working in your browser");
  const running = { ...row("b", 0, "running"), last_turn_browsing: true };
  expect(rowState(running, viewOf("a", [turn("working")]))).toBe("Working in your browser");
});

// A BROWSER RUN THAT ASKS THE PERSON SAYS SO, in its own conversation and in
// every other row: the app asking to allow a site, or a page handed to them,
// is "Needs your input", never the run at work. Mutation: read a waiting
// browser_open as the run working, and this fails.
test("a browser run waiting on the person's answer says it needs their input", () => {
  const asking = {
    ...turn("browsing"),
    steps: [{ tool: "browser_open", state: "waiting" }],
  } as unknown as TurnView;
  expect(rowState(row("a", 0), viewOf("a", [asking]))).toBe("Needs your input");
  const reading = {
    ...turn("browsing"),
    steps: [
      { tool: "browser_open", state: "done" },
      { tool: "browser_read", state: "waiting" },
    ],
  } as unknown as TurnView;
  expect(rowState(row("a", 0), viewOf("a", [reading]))).toBe("Working in your browser");
  const other = {
    ...row("b", 0, "waiting_for_approval"),
    last_turn_browsing: true,
    last_turn_needs_input: true,
  };
  expect(rowState(other, viewOf("a", [turn("working")]))).toBe("Needs your input");
});

// STOP IS OFFERED WHILE THE ASSISTANT WORKS, never while it waits on the
// person: a change to approve, a page handed to them, or the app asking about
// a site or the page in front is answered where it asks. Mutation: offer Stop to a run the app is
// asking about, and this fails.
test("Stop is offered while a browser run works and not while it asks the person", () => {
  const at = (tool: string, state: string) =>
    ({ ...turn("browsing"), steps: [{ tool, state }] }) as unknown as TurnView;
  expect(stoppable(at("browser_read", "waiting"))).toBe(true);
  expect(stoppable(at("browser_open", "waiting"))).toBe(false);
  expect(stoppable(at("browser_use_tab", "waiting"))).toBe(false);
  expect(stoppable(at("browser_tabs", "waiting"))).toBe(true);
  expect(stoppable(at("browser_handoff", "waiting"))).toBe(false);
  expect(stoppable(turn("awaiting_approval"))).toBe(false);
  expect(stoppable(turn("working"))).toBe(true);
  expect(stoppable(null)).toBe(false);
});

/** The engine's list of conversations: refused for now naming `wait` seconds, then answered. */
function listRefusedFor(wait: number) {
  const asked: URL[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input));
      asked.push(url);
      if (asked.length > 1) return engineJson({ conversations: [row("a", 60_000)] }, 200);
      return engineJson({ error: "unavailable", message: "Not yet." }, 503, {
        "Retry-After": String(wait),
      });
    }),
  );
  return asked;
}

// THE LIST REFUSED FOR NOW is read again once the wait the engine named is out,
// and not before, still loading meanwhile; read once, the page said it could
// not read the list while the engine had said when it could. Mutation: read once.
test("the list the engine refused naming a wait is read again once it is out", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const asked = listRefusedFor(2);
  const history = renderHook(() => useHistory("", ""));
  await afterMicrotasks();
  expect(history.result.current).toMatchObject({ rows: null, failed: null, loading: true });
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(asked).toHaveLength(1);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await afterMicrotasks();
  expect(asked).toHaveLength(2);
  expect(history.result.current.rows?.map((r) => r.id)).toEqual(["a"]);
  expect(history.result.current).toMatchObject({ failed: null, loading: false });
});

// A PAGE LEFT DURING THE WAIT reads nothing more: its going ends the list's
// read, and the wait with it. Mutation: drop that abort, and this fails.
test("the list whose page was left during the engine's wait is not read again", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const asked = listRefusedFor(2);
  const history = renderHook(() => useHistory("", ""));
  await afterMicrotasks();
  history.unmount();
  await act(() => vi.advanceTimersByTimeAsync(30_000));
  expect(asked).toHaveLength(1);
});
