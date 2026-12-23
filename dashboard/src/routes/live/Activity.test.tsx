/**
 * What the event log asks the engine, and how often.
 *
 * This screen is the one place in the dashboard where a time window is
 * deliberately NOT aligned to a bucket — a list's newest row is the newest row
 * — so its two edges are the clock itself, moving once a second under the
 * shared ticker. Everything else on the screen has to be keyed on the window's
 * IDENTITY rather than on those instants, and nothing on screen says when that
 * stops being true: a log that silently re-pages itself looks exactly like a
 * log that works, right up until a reader presses "Load older" and watches the
 * rows they fetched vanish a second later.
 *
 * So the invariant is counted rather than rendered: one window, one first page,
 * one axis query, however long the tab stays open.
 */

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { Activity } from "./Activity.tsx";
import { eventDay as dayKey } from "~/components/EventGrid.tsx";
import { pinZoneForTest } from "~/lib/prefs.ts";
import { fmtDate } from "~/lib/format.ts";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { withDerived } from "~/test/org.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { healthFrame } from "~/test/health.ts";
import type { EngineHealth } from "~/contract/health.ts";
import { fmtTime } from "~/lib/format.ts";
import { withoutActor } from "~/lib/words.ts";

// HOW MUCH OF THE LOG EACH CHANGE DRAWS, counted where the grid draws it: a
// row's time cell is the one caller of `fmtTime` on this screen (a row's
// cells drawn), and the grid's title for "What happened" the one caller of
// `withoutActor` (a row laid out by the grid at all).
vi.mock("~/lib/format.ts", async (importOriginal) => {
  const real = await importOriginal<typeof import("~/lib/format.ts")>();
  return { ...real, fmtTime: vi.fn(real.fmtTime) };
});
vi.mock("~/lib/words.ts", async (importOriginal) => {
  const real = await importOriginal<typeof import("~/lib/words.ts")>();
  return { ...real, withoutActor: vi.fn(real.withoutActor) };
});
const cellsDrawn = vi.mocked(fmtTime);
const rowsLaidOut = vi.mocked(withoutActor);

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
  vi.useFakeTimers();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

/** Mount the log over a socket that counts what it is asked, and for what. */
function mount() {
  const asked: { what: string; params: Record<string, unknown> }[] = [];
  const store = new Store();
  const socket = new LiveSocket(store);
  (
    socket as unknown as {
      query: (what: string, params?: Record<string, unknown>) => Promise<unknown>;
    }
  ).query = (what: string, params: Record<string, unknown> = {}) => {
    asked.push({ what, params });
    if (what === "events") {
      return Promise.resolve({
        events: [
          {
            id: "e-1",
            type: "task_assigned",
            category: "task",
            source: "engine",
            actor: "CEO",
            summary: "opened a task",
            timestamp: new Date(Date.now() - 60_000).toISOString(),
            failed: false,
          },
        ],
        next: { before_time: new Date(Date.now() - 60_000).toISOString(), before_id: "e-1" },
        exhausted: false,
      });
    }
    if (what === "event_series") {
      return Promise.resolve({
        bucket: "hour",
        since: String(params.since ?? ""),
        until: String(params.until ?? ""),
        bars: [],
        total: 0,
        failed: 0,
        by_category: {},
      });
    }
    return Promise.resolve({});
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  return { asked, count: (what: string) => asked.filter((a) => a.what === what).length };
}

// THE CLOCK IS NOT A NEW WINDOW.
//
// `useTimeRange(..., false)` recomputes `since`/`until` from `Date.now()` on
// every tick of the shared ticker, so both the paging reset and the axis query
// used to change identity once a second: the reset dropped `older`, `cursor`
// and `exhausted` and the guarded first-page effect immediately asked for page
// one again, while the axis re-asked the engine for bars it had just drawn.
// One tab, two queries a second, and a reader's fetched history gone.
test("a passing second is not a new window: the log pages once and asks its axis once", async () => {
  // Mid-hour, so the five ticks below cross no edge of the default day's
  // hourly axis: a tick that did is a new bar, which the axis rightly asks
  // for, and the wall clock put one there whenever the suite ran on the hour.
  vi.setSystemTime(new Date("2026-11-18T13:20:00Z"));
  const { count } = mount();
  // The mount's own round trips, and nothing else.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(count("events")).toBe(1);
  expect(count("event_series")).toBe(1);

  // Five ticks of the shared clock — five re-renders with five fresh pairs of
  // instants behind them.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5_000);
  });
  expect(count("events")).toBe(1);
  expect(count("event_series")).toBe(1);
});

// AN EMPTY LIST IS A CLAIM, AND A REFUSED PAGE IS NOT ONE.
//
// The first page of a window is asked for at mount, so an empty-state rendered
// on "no rows and not loading" fired on every load and, worse, stayed up when
// the page came back refused: the footer drew the engine's refusal and the body
// above it told the reader their company had published nothing. Three states,
// one of which is an answer.
test("a refused first page is not a company that has published nothing", async () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "events" ? Promise.reject(new Error("query_failed")) : new Promise(() => {});
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(screen.getByText(/the engine failed to answer\./)).toBeTruthy();
  expect(screen.queryByText("Nothing has been published yet")).toBeNull();
});

// AND A REFUSED PAGE KEEPS THE CONTROL THAT ASKS IT AGAIN: the first page of
// the window is said as the refusal it was, with the control beside it rather
// than in its place, where it left a reader nothing to press. Mutation: draw
// the refusal in the control's place again, and there is nothing to press.
test("a refused first page keeps the control that asks it again", async () => {
  let failures = 1;
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) => {
    if (what !== "events") return new Promise(() => {});
    if (failures-- > 0) return Promise.reject(new Error("query_failed"));
    return Promise.resolve({
      events: [
        {
          id: "e-1",
          type: "task_assigned",
          category: "task",
          source: "engine",
          actor: "CEO",
          summary: "opened a task",
          timestamp: new Date(Date.now() - 60_000).toISOString(),
          failed: false,
        },
      ],
      next: null,
      exhausted: true,
    });
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(screen.getByText(/the engine failed to answer\./)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /^Load \d+ older$/ }));
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(screen.getByText("opened a task")).toBeTruthy();
  expect(screen.queryByText(/the engine failed to answer\./)).toBeNull();
});

// AND A PAGE STILL IN FLIGHT IS NOT ONE EITHER.
test("a first page still in flight is not a company that has published nothing", () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: () => Promise<unknown> }).query = () => new Promise(() => {});
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  expect(screen.queryByText("Nothing has been published yet")).toBeNull();
  expect(screen.getByText("Loading…")).toBeTruthy();
});

// AND THE CONTROL: a window that answered with no rows says so.
test("a window the engine answered with no rows says the log is empty", async () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what: string) =>
    what === "events"
      ? Promise.resolve({ events: [], next: null, exhausted: true })
      : new Promise(() => {});
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  expect(screen.getByText("Nothing has been published yet")).toBeTruthy();
});

// AND THE AXIS ASKS ON WHOLE BUCKETS.
//
// The other half of the same fix, and the half a call count cannot see: the
// edges handed to `event_series` are snapped OUT to the bucket the chart draws
// in, which is both what keeps the query's identity still and what makes the
// bars cover the window the badge names. Asked with the raw clock they carried
// a millisecond, which is what re-keyed the query every tick. The clock sits
// on an hour, which starts the bucket in progress: rounded up with `Math.ceil`,
// the axis ended on the clock and left that hour off the chart.
test("the axis is asked for whole buckets, never for the clock's own millisecond", async () => {
  vi.setSystemTime(new Date("2026-11-18T13:00:00Z"));
  const { asked } = mount();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
  const series = asked.find((a) => a.what === "event_series");
  expect(series).toBeTruthy();
  const since = Date.parse(String(series!.params.since));
  const until = Date.parse(String(series!.params.until));
  // The default window is `1d`, whose bucket is the hour.
  expect(series!.params.bucket).toBe("hour");
  expect(series!.params.until).toBe("2026-11-18T14:00:00.000Z");
  expect(series!.params.since).toBe("2026-11-17T14:00:00.000Z");
  expect(until - since).toBe(24 * 3_600_000);
});

/**
 * A DAY HEADING GROUPS IN THE ZONE IT NAMES.
 *
 * The heading renders through `fmtDate`, which formats in the zone the reader
 * chose; the split that decides where a heading goes used to read
 * `getFullYear/getMonth/getDate` off a `Date`, which is the BROWSER's day. A
 * reader viewing a company from another zone then got rows grouped on one
 * boundary under a heading naming another.
 *
 * The suite runs in Europe/Berlin (see vitest.config.ts, which picks a zone
 * with an offset on purpose), so these three instants separate the two
 * readings cleanly at UTC+14:
 *
 *   09:00Z  Berlin 14 Sep   Kiritimati 14 Sep
 *   11:00Z  Berlin 14 Sep   Kiritimati 15 Sep
 *   +1d 05:00Z  Berlin 15 Sep   Kiritimati 15 Sep
 *
 * So the first pair must SPLIT and the second must GROUP, and the browser's
 * own day says the opposite of both.
 */
test("a day heading splits on the reader's chosen zone, not the browser's", () => {
  pinZoneForTest("Pacific/Kiritimati");
  try {
    const before = dayKey("2026-09-14T09:00:00Z");
    const after = dayKey("2026-09-14T11:00:00Z");
    const nextMorning = dayKey("2026-09-15T05:00:00Z");
    // One Berlin day, two Kiritimati days: two headings.
    expect(before, "two Kiritimati days were drawn under one heading").not.toBe(after);
    // Two Berlin days, one Kiritimati day: one heading.
    expect(after, "one Kiritimati day was split across two headings").toBe(nextMorning);
  } finally {
    pinZoneForTest("");
  }
});

// AND THE KEY IS THE LABEL, which is what makes the case above true by
// construction rather than by two pieces of date arithmetic agreeing. Asserted
// against `fmtDate` itself rather than against a format: the shape a date
// takes is the reader's `dates()` preference, and pinning one here would make
// this case fail the day somebody changes that default for reasons that have
// nothing to do with grouping.
test("the key a heading groups on is the string it draws", () => {
  pinZoneForTest("Pacific/Kiritimati");
  try {
    for (const ts of ["2026-09-14T09:00:00Z", "2026-09-14T11:00:00Z", "2026-09-15T05:00:00Z"]) {
      expect(dayKey(ts)).toBe(fmtDate(ts));
    }
  } finally {
    pinZoneForTest("");
  }
});

// ONE SEAT'S EVENTS, which is where a profile's "Events" lands. The engine
// narrows every page and the axis by the handle; the LIVE rows arrive on the
// socket for every seat, so the log narrows those itself — by the id the
// engine stamps on each row, never by the actor's display name.
test("a seat's log asks for that seat and shows only its live rows", async () => {
  location.hash = "#/live/events?seat=swe";
  const asked: { what: string; params: Record<string, unknown> }[] = [];
  const store = new Store();
  store.applyOrg(
    withDerived({
      roles: [
        { name: "SWE", handle: "swe" },
        { name: "CTO", handle: "cto" },
      ],
    }),
  );
  store.applySeats([
    { role: "SWE", handle: "swe", agent_id: "a-swe" },
    { role: "CTO", handle: "cto", agent_id: "a-cto" },
  ]);
  const live = (id: string, agentId: string, summary: string) => ({
    id,
    type: "task_assigned",
    category: "task",
    source: "engine",
    actor: "engine",
    summary,
    timestamp: new Date(Date.now() - 1_000).toISOString(),
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    failed: false,
    agent_id: agentId,
  });
  store.applyEvent(live("l-1", "a-swe", "swe opened a task"));
  store.applyEvent(live("l-2", "a-cto", "cto opened a task"));
  const socket = new LiveSocket(store);
  (
    socket as unknown as {
      query: (what: string, params?: Record<string, unknown>) => Promise<unknown>;
    }
  ).query = (what: string, params: Record<string, unknown> = {}) => {
    asked.push({ what, params });
    if (what === "events") return Promise.resolve({ events: [], next: null, exhausted: true });
    return Promise.resolve({ bucket: "hour", bars: [], total: 0, failed: 0, by_category: {} });
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
  expect(asked.find((a) => a.what === "events")?.params.seat).toBe("swe");
  expect(asked.find((a) => a.what === "event_series")?.params.seat).toBe("swe");
  // AND THE FEED'S ROWS ALONE, on every page and the axis: the head of this
  // log is the live ring, which holds no accounting row, so a page or a bar
  // that held them would be another log than the one being scrolled.
  for (const what of ["events", "event_series"]) {
    expect(asked.find((a) => a.what === what)?.params.feed_only, what).toBe("true");
  }
  expect(screen.getByText("swe opened a task")).toBeTruthy();
  expect(screen.queryByText("cto opened a task")).toBeNull();
  // THE FILTER SAYS WHOSE LOG THIS IS, by name, and takes itself off.
  fireEvent.click(screen.getByRole("button", { name: "Remove filter: only SWE's events" }));
  expect(location.hash).not.toContain("seat=");
  expect(screen.getByText("cto opened a task")).toBeTruthy();
  location.hash = "#/";
});

/**
 * Mount the log at `hash` over a store holding `live` rows, answering the
 * pages and the axis with `answer`; returns what each question was asked.
 */
/** The store the last `mountAt` mounted over, for a case that pushes into it. */
const storeOf: { current: Store | null } = { current: null };

async function mountAt(
  hash: string,
  live: Record<string, unknown>[],
  answer: (what: string) => unknown = (what) =>
    what === "events"
      ? { events: [], next: null, exhausted: true }
      : { bucket: "hour", bars: [], total: 0, failed: 0, by_category: {} },
  health?: EngineHealth,
) {
  location.hash = hash;
  const asked: { what: string; params: Record<string, unknown> }[] = [];
  const store = new Store();
  storeOf.current = store;
  if (health) store.applyHealth(health);
  for (const row of live) store.applyEvent(row as never);
  const socket = new LiveSocket(store);
  (
    socket as unknown as {
      query: (what: string, params?: Record<string, unknown>) => Promise<unknown>;
    }
  ).query = (what: string, params: Record<string, unknown> = {}) => {
    asked.push({ what, params });
    return Promise.resolve(answer(what));
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
  return asked;
}

function liveRow(id: string, summary: string, over: Record<string, unknown> = {}) {
  return {
    id,
    type: "meet_message_sent",
    category: "meet",
    source: "engine",
    actor: "engine",
    summary,
    timestamp: new Date(Date.now() - 1_000).toISOString(),
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    failed: false,
    ...over,
  };
}

// ONE TRACE IS THE ENGINE'S FILTER, asked by the wire's name, and the live
// rows are narrowed by the same value each row carries. A trace's "In the
// log" lands here; carried as the text search instead, the id matches no
// summary the engine writes, and the log opens empty.
//
// Mutation: drop `trace_id` from the filters, and the pages and the axis are
// asked for the whole log.
test("a trace narrows the pages, the axis and the live rows", async () => {
  const asked = await mountAt("#/live/events?trace=tr-1", [
    liveRow("l-1", "in the trace", { trace_id: "tr-1" }),
    liveRow("l-2", "another trace", { trace_id: "tr-2" }),
  ]);
  for (const what of ["events", "event_series"]) {
    expect(asked.find((a) => a.what === what)?.params.trace_id).toBe("tr-1");
  }
  expect(screen.getByText("in the trace")).toBeTruthy();
  expect(screen.queryByText("another trace")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Remove filter: only trace tr-1's events" }));
  expect(location.hash).not.toContain("trace=");
  location.hash = "#/";
});

// ONE MEET IS THE ENGINE'S FILTER TOO, and a page's rows are kept by the meet
// each names, as the live ones are: a page read back from the store named none,
// so the log a meet's page links to dropped every row the engine had answered.
//
// Mutation: narrow the rows by another field, or drop `meet_id` from the
// filters.
test("a meet narrows the pages, the axis and every row, live or read back", async () => {
  const stored = liveRow("s-1", "swe joined the meet", { meet_id: "m-1", type: "meet_joined" });
  const asked = await mountAt(
    "#/live/events?meet=m-1&window=30d",
    [
      liveRow("l-1", "pm spoke in the meet", { meet_id: "m-1" }),
      liveRow("l-2", "another meet", { meet_id: "m-2" }),
    ],
    (what) =>
      what === "events"
        ? { events: [stored], next: null, exhausted: true }
        : { bucket: "day", bars: [], total: 0, failed: 0, by_category: {} },
  );
  for (const what of ["events", "event_series"]) {
    expect(asked.find((a) => a.what === what)?.params.meet_id).toBe("m-1");
  }
  expect(screen.getByText("swe joined the meet")).toBeTruthy();
  expect(screen.getByText("pm spoke in the meet")).toBeTruthy();
  expect(screen.queryByText("another meet")).toBeNull();
  location.hash = "#/";
});

// "FAILURES ONLY" IS ASKED OF THE ENGINE, on the pages and the axis alike.
//
// It narrowed the rows this tab held, so the axis counted every event in the
// window while the list showed the failures among the newest hundred — and
// every older page came back unfiltered for the mark to hide.
//
// Mutation: drop `failed` from the filters, and neither question carries it.
test("failures only is a filter the engine applies", async () => {
  const asked = await mountAt("#/live/events?failed=true", [
    liveRow("l-5", "it broke", { failed: true }),
    liveRow("l-6", "it worked"),
  ]);
  for (const what of ["events", "event_series"]) {
    expect(asked.find((a) => a.what === what)?.params.failed).toBe("true");
  }
  expect(screen.getByText("it broke")).toBeTruthy();
  expect(screen.queryByText("it worked")).toBeNull();
  // THE END OF A FILTERED ANSWER IS THE FILTER'S, not the store's retention.
  //
  // Mutation: word the exhausted footer for the store again.
  await afterMicrotasks();
  expect(screen.getByText("No older event in this window matches these filters.")).toBeTruthy();
  expect(screen.queryByText(/retained history/)).toBeNull();
  location.hash = "#/";
});

// THE LIVE ROWS ARE THE PUSH, seeded at this node's boot from every node it
// could reach: a node the seed missed is a node this log is missing too.
//
// Mutation: leave `seeded_from` out of the note, and node-c is not named.
test("a live log seeded without a node names it", async () => {
  await mountAt("#/live/events", [], undefined, {
    ...healthFrame(),
    seeded_from: {
      complete: false,
      nodes: [
        { id: "node-a", answered: true, error: "" },
        { id: "node-c", answered: false, error: "no answer inside the read budget" },
      ],
    },
  });
  expect(screen.getByText("node-c")).toBeTruthy();
  expect(screen.getByText("This log is missing 1 node")).toBeTruthy();
  location.hash = "#/";
});

// A NODE THAT DID NOT ANSWER IS NAMED, off the page's coverage and the axis's.
test("a log missing a node names it", async () => {
  const coverage = {
    nodes: [
      { id: "node-a", answered: true, error: "" },
      { id: "node-b", answered: false, error: "no answer inside the read budget" },
    ],
    complete: false,
  };
  await mountAt("#/live/events", [], (what) =>
    what === "events"
      ? { events: [], next: null, exhausted: true, coverage }
      : { bucket: "hour", bars: [], total: 0, failed: 0, by_category: {}, coverage },
  );
  expect(screen.getByText("node-b")).toBeTruthy();
  expect(screen.getByText("This log is missing 1 node")).toBeTruthy();
  location.hash = "#/";
});

// THE COUNT IN FLIGHT IS THE CHART'S OWN BOX: the When card was a title over
// an empty frame, which reads as a window nothing was published in.
test("the When chart in flight is a skeleton, not an empty card", () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  (socket as unknown as { query: () => Promise<unknown> }).query = () => new Promise(() => {});
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <Activity />
      </Router>
    </ClientContext.Provider>,
  );
  const card = screen.getByText("When").closest(".crewlet-card") as HTMLElement;
  expect(card.querySelector(".crewlet-skeleton")).not.toBeNull();
  expect(screen.queryByText("Nothing was published in this window")).toBeNull();
});

/** The event rows the log's grid has in the document. */
function drawnRows(): number {
  return screen
    .getByRole("table", { name: "Events" })
    .querySelectorAll(".crewlet-data-grid__row:not(.crewlet-data-grid__row--summary)").length;
}

/** `n` live rows, newest first, each a second older than the one before. */
function liveRows(n: number, prefix = "l"): Record<string, unknown>[] {
  // Applied oldest first, as the socket pushes them.
  return Array.from({ length: n }, (_, i) =>
    liveRow(`${prefix}-${n - 1 - i}`, `live ${n - 1 - i}`, {
      timestamp: new Date(Date.now() - 60_000 - (n - 1 - i) * 1_000).toISOString(),
    }),
  );
}

/** A page of `n` rows the engine answers, an hour older than the live ring. */
function enginePage(n: number, from: number) {
  return Array.from({ length: n }, (_, i) =>
    liveRow(`p-${from + i}`, `paged ${from + i}`, {
      timestamp: new Date(Date.now() - 3_600_000 - (from + i) * 1_000).toISOString(),
    }),
  );
}

// THE LOG DRAWS A PAGE, NOT EVERYTHING IT HOLDS. The live ring (400 rows) and
// the window's first page (100) were all drawn on open: about ten thousand
// elements, which held the main thread for seconds. "Load older" draws the
// next page from what the tab holds before it asks the engine for more.
//
// Mutation: hand the grid every row (`rows` for `page.rows`), and all five
// hundred are in the document; reveal no held row, and the press asks the
// engine at once.
test("five hundred events draw one page, and Load older draws the next", async () => {
  let pages = 0;
  const asked = await mountAt("#/live/events", liveRows(400), (what) => {
    if (what !== "events")
      return { bucket: "hour", bars: [], total: 0, failed: 0, by_category: {} };
    const from = pages++ * 100;
    return {
      events: enginePage(100, from),
      next: { before_time: new Date(0).toISOString(), before_id: `p-${from + 99}` },
      exhausted: false,
    };
  });
  const fetched = () => asked.filter((a) => a.what === "events").length;
  expect(fetched()).toBe(1);
  expect(drawnRows()).toBe(100);
  expect(screen.getByText(/100 of 500 shown/)).toBeTruthy();

  // FOUR PRESSES draw the rest of what the tab holds, and ask nothing.
  for (const shown of [200, 300, 400, 500]) {
    fireEvent.click(screen.getByRole("button", { name: "Load 100 older" }));
    await afterMicrotasks();
    expect(drawnRows()).toBe(shown);
  }
  expect(fetched()).toBe(1);

  // THE NEXT asks the engine, and draws what it answers as it lands.
  fireEvent.click(screen.getByRole("button", { name: "Load 100 older" }));
  await afterMicrotasks();
  expect(fetched()).toBe(2);
  expect(drawnRows()).toBe(600);
  location.hash = "#/";
});

// THE OLDEST EVENT IS THE LAST ONE DRAWN, never the engine's last page while
// rows it held are still undrawn: "That is the oldest event in this window"
// over a page with four hundred older rows behind it is a false statement.
//
// Mutation: end the footer on `exhausted` alone.
test("the log says it reached the oldest event only once every held row is drawn", async () => {
  await mountAt("#/live/events", liveRows(150), (what) =>
    what === "events"
      ? { events: [], next: null, exhausted: true }
      : { bucket: "hour", bars: [], total: 0, failed: 0, by_category: {} },
  );
  expect(drawnRows()).toBe(100);
  expect(screen.queryByText("That is the oldest event in this window.")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Load 100 older" }));
  await afterMicrotasks();
  expect(drawnRows()).toBe(150);
  expect(screen.getByText("That is the oldest event in this window.")).toBeTruthy();
  location.hash = "#/";
});

// A PASSING SECOND HANDS THE GRID NOTHING NEW. The window's edges are the
// clock, so the log's rows were filtered into a new list every second, and
// the grid laid every row out again for as long as the tab stayed open. (A
// row's "how long ago" still moves: its own time cell reads the clock.)
//
// Mutation: hand the grid the filtered list itself (no `useStableList`), and
// every drawn row is laid out once a second.
test("a passing second lays out no row of the log again", async () => {
  await mountAt("#/live/events", liveRows(50));
  expect(drawnRows()).toBe(50);
  rowsLaidOut.mockClear();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5_000);
  });
  expect(rowsLaidOut).not.toHaveBeenCalled();
  location.hash = "#/";
});

// A PUSH DRAWS ITS OWN ROW, and the grid lays out one page at most: each
// event the socket pushed drew every row the log held again, which is what
// froze the tab for as long as events streamed in.
//
// Mutation: draw the cells inline in the grid, and every row is drawn again;
// hand the grid every held row, and the push lays out all of them.
test("a pushed event draws its own row, and the grid lays out one page at most", async () => {
  const live = liveRows(400);
  await mountAt("#/live/events", live);
  rowsLaidOut.mockClear();
  cellsDrawn.mockClear();
  await act(async () => {
    storeOf.current!.applyEvent(
      liveRow("pushed", "just pushed", {
        timestamp: new Date(Date.now() - 30_000).toISOString(),
      }) as never,
    );
  });
  expect(screen.getByText("just pushed")).toBeTruthy();
  expect(cellsDrawn).toHaveBeenCalledTimes(1);
  // ONE PAGE laid out by the grid (its title for each row), and the pushed
  // row's own cell: never the four hundred rows this tab holds.
  expect(rowsLaidOut.mock.calls.length).toBeLessThanOrEqual(100 + 1);
  location.hash = "#/";
});
