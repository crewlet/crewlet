/**
 * The keepalive: a tab that only listens to the socket still makes the engine
 * hear from it once per re-issue interval, so the session's idle deadline
 * moves while somebody is looking at the page.
 *
 * What these protect, in the order they cost when they go: a listening tab is
 * kept signed in WHETHER OR NOT IT IS VISIBLE (an open live view is somebody
 * using the dashboard); a tab whose socket is down asks nothing (there is no
 * live view to keep); and a tab another request already renewed asks nothing
 * either, because that answer re-issued the cookie just as well — an answer,
 * never the chunks a stream reads after one, which carry no cookie.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { SESSION_KEEPALIVE_MS, SessionKeepAlive } from "./keepalive.ts";
import { rest } from "./rest.ts";
import { READER_HEADER } from "../contract/identity.ts";
import { currentSessionNeed, sessionRestored, setTabReader } from "./signin.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";

/** Every path the engine was asked, in order. */
let asked: string[] = [];

beforeEach(() => {
  asked = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      asked.push(new URL(String(input), "http://engine.test").pathname);
      return new Response(JSON.stringify({ login: "jane.doe" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }),
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
  sessionRestored();
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
});

/**
 * Every request in flight lands. A TASK BOUNDARY, NOT A WAIT FOR TIME: a
 * stubbed request and what this module does with its answer are all
 * microtasks, and every one of them has run once a zero-delay timer fires.
 */
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

/** An instant a whole interval past anything this module has heard answered. */
const later = () => Date.now() + SESSION_KEEPALIVE_MS + 1;

test("an open socket nothing else renewed reads the session, hidden or not", async () => {
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  new SessionKeepAlive({ connected: true }).tick(later());
  await settle();
  expect(asked).toEqual(["/auth/session"]);
});

test("a socket that is down asks nothing", async () => {
  new SessionKeepAlive({ connected: false }).tick(later());
  await settle();
  expect(asked).toEqual([]);
});

test("a request answered inside the interval already renewed the session", async () => {
  await rest.get("/health");
  asked = [];
  new SessionKeepAlive({ connected: true }).tick(Date.now());
  await settle();
  expect(asked).toEqual([]);
});

// A STREAM IS ANSWERED ONCE. The engine re-issues the cookie only on an
// answer's headers, so the chunks a stream reads after them renew nothing:
// counted as answers, they kept the keepalive quiet for as long as a stream
// ran, and the session idled out under the person reading it. Mutation: mark
// the engine as having answered on every chunk, and the tick asks nothing.
test("a stream's chunks do not stand in for an answer that renewed the session", async () => {
  vi.useFakeTimers({ toFake: ["Date"] });
  const reading = new AbortController();
  try {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = new URL(String(input), "http://engine.test").pathname;
        asked.push(path);
        if (path === "/auth/session") {
          return new Response(JSON.stringify({ login: "jane.doe" }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        const chunk = new TextEncoder().encode(": keepalive\n\n");
        return new Response(new ReadableStream({ pull: (body) => body.enqueue(chunk) }), {
          status: 200,
          headers: { "Content-Type": "text/event-stream" },
        });
      }),
    );
    // IN THE PAST, so the tick's own answer leaves no instant ahead of the
    // real clock for a later case's tick to measure from.
    const opened = Date.now() - 2 * SESSION_KEEPALIVE_MS;
    vi.setSystemTime(opened);
    const body = await rest.stream("/assistant/conversations/c/stream", {
      signal: reading.signal,
    });
    // Chunks keep arriving for longer than a whole interval past the answer.
    for (const after of [SESSION_KEEPALIVE_MS / 2, SESSION_KEEPALIVE_MS + 1]) {
      vi.setSystemTime(opened + after);
      expect(await body.next()).not.toBeNull();
    }
    asked = [];
    new SessionKeepAlive({ connected: true }).tick(Date.now());
    await settle();
    expect(asked).toEqual(["/auth/session"]);
  } finally {
    reading.abort();
    vi.useRealTimers();
  }
});

// THE CADENCE IS THE ENGINE'S RE-ISSUE INTERVAL: sooner re-issues nothing,
// later leaves an interval unrenewed.
test("ticks once per re-issue interval while started, and not after stop", () => {
  vi.useFakeTimers();
  try {
    const keep = new SessionKeepAlive({ connected: true });
    const tick = vi.spyOn(keep, "tick").mockImplementation(() => {});
    keep.start();
    vi.advanceTimersByTime(SESSION_KEEPALIVE_MS - 1);
    expect(tick).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(tick).toHaveBeenCalledTimes(1);
    keep.stop();
    vi.advanceTimersByTime(SESSION_KEEPALIVE_MS * 3);
    expect(tick).toHaveBeenCalledTimes(1);
  } finally {
    vi.useRealTimers();
  }
});

// A SESSION THAT ENDED WHILE THE TAB ONLY LISTENED is learned here first, and
// noted where every refusal is, so the person is sent to sign in: the
// engine's 401 alone, since a proxy's says nothing of the engine's session.
// Mutation: note a 401 whoever wrote it, and the proxy's sends the tab to sign
// in.
test("a keepalive the engine answered 401 notes that the session needs a sign-in", async () => {
  const answering = (marked: boolean) =>
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify({ error: "invalid_token" }), {
            status: 401,
            headers: { "Content-Type": "application/json", ...(marked ? ENGINE_HEADERS : {}) },
          }),
      ),
    );
  answering(false);
  new SessionKeepAlive({ connected: true }).tick(later());
  await settle();
  expect(currentSessionNeed(), "a proxy's 401").toBeNull();
  answering(true);
  new SessionKeepAlive({ connected: true }).tick(later());
  await settle();
  expect(currentSessionNeed(), "the engine's 401").toBe("sign_in");
});

// A TAB THAT ONLY LISTENS LEARNS THE BROWSER CHANGED HANDS HERE. Somebody
// signed in as somebody else in another tab and this tab's socket never heard
// the close of its session: its next keepalive names the reader it was drawn
// for, the engine refuses it `reader_changed`, and the tab is handed over
// within two intervals rather than drawing the last person's company for as
// long as it stays open. Mutation: read the session for nobody, as the frame
// does, and this tab is never told.
test("a keepalive names the tab's reader, and a refusal for it hands the tab over", async () => {
  let moved = 0;
  const uninstall = setTabReader({ current: () => "p-0", moved: () => moved++ });
  const named: (string | null)[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      named.push(new Headers(init?.headers).get(READER_HEADER));
      return new Response(JSON.stringify({ error: "reader_changed" }), {
        status: 409,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  try {
    new SessionKeepAlive({ connected: true }).tick(later());
    await settle();
    expect(named).toEqual(["p-0"]);
    expect(moved).toBe(1);
  } finally {
    uninstall();
  }
});

/**
 * The engine answering the session read: refused once with its `503`, naming
 * `retryAfter` (seconds) or no wait where it is null, then answered.
 */
function refusedOnce(retryAfter: string | null): void {
  let refused = false;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      asked.push(new URL(String(input), "http://engine.test").pathname);
      if (refused) {
        return new Response(JSON.stringify({ login: "jane.doe" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      refused = true;
      const wait: Record<string, string> = retryAfter === null ? {} : { "Retry-After": retryAfter };
      return new Response(JSON.stringify({ error: "identity_unavailable" }), {
        status: 503,
        headers: { "Content-Type": "application/json", ...wait, ...ENGINE_HEADERS },
      });
    }),
  );
}

/** Moves the faked clock by `ms`, then lets every read it started land. */
async function advance(ms: number): Promise<void> {
  await vi.advanceTimersByTimeAsync(ms);
  await afterMicrotasks();
}

// A READ THE ENGINE REFUSED NAMING A WAIT RENEWED NOTHING, though it counts as
// an answer, so the next tick passes over the tab: it is made again once the
// wait is out, and no sooner. Mutation: drop that refusal as any failure is
// dropped, and the session goes a whole interval more unrenewed.
test("a keepalive the engine refused naming a wait is read again once the wait is out", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  const keep = new SessionKeepAlive({ connected: true });
  try {
    refusedOnce("2");
    keep.start();
    keep.tick(later());
    await afterMicrotasks();
    expect(asked).toEqual(["/auth/session"]);
    await advance(1_999);
    expect(asked).toEqual(["/auth/session"]);
    await advance(1);
    expect(asked).toEqual(["/auth/session", "/auth/session"]);
    await advance(30_000);
    expect(asked).toHaveLength(2);
  } finally {
    keep.stop();
    vi.useRealTimers();
  }
});

// NOTHING ELSE IS ASKED BEFORE THE NEXT TICK: a refusal naming no wait is one
// no wait repairs, and a keepalive stopped, with its read out or during the
// engine's wait, makes no read after it. Mutations: read again after any
// failure, or arm or keep the read due past stop, and the case for it fails.
test.each([
  { what: "refused naming no wait", retryAfter: null, stop: "never" },
  { what: "stopped with its read out", retryAfter: "2", stop: "before" },
  { what: "stopped during the engine's wait", retryAfter: "2", stop: "after" },
])("a keepalive $what asks nothing more before the next tick", async ({ retryAfter, stop }) => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  const keep = new SessionKeepAlive({ connected: true });
  try {
    refusedOnce(retryAfter);
    keep.start();
    keep.tick(later());
    if (stop === "before") keep.stop();
    await afterMicrotasks();
    expect(asked).toEqual(["/auth/session"]);
    if (stop === "after") keep.stop();
    await advance(30_000);
    expect(asked).toEqual(["/auth/session"]);
  } finally {
    keep.stop();
    vi.useRealTimers();
  }
});
