/**
 * The publish checks asked while a page is written, over a fake engine that
 * answers the check route: a spent budget is waited out, on the case's clock.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { RETRY_AFTER_MAX_MS } from "~/contract/retry.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { settled } from "~/test/settle.ts";
import { CHECK_PAUSE_MS, useChecks } from "./useChecks.ts";

const FILES = [{ path: "index.html", text: "<!doctype html>\n<title>Venue poll</title>\n" }];

/** How many times the check route was asked. */
let asked: number;
/** The `Retry-After` the refusal of the first check names, or null for none. */
let named: string | null;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  asked = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      asked++;
      // A PROXY'S 429, with no engine mark, which the hook waits out too.
      if (asked === 1) {
        return new Response("", {
          status: 429,
          headers: named === null ? {} : { "Retry-After": named },
        });
      }
      return engineJson({ refusals: [], warnings: [] }, 200);
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

// A SPENT BUDGET IS WAITED OUT FOR THE WAIT IT NAMED, a second at least and
// thirty seconds at most (`throttledWaitMs`). A zero, or no header, which a
// proxy can send, asked again at once meets the same refusal; an hour
// unbounded leaves the page unchecked for the hour, and a month, past 2^31-1
// ms, fires the timer at once: a check every millisecond the budget is spent.
// Mutations: drop the floor; wait the header unbounded.
test("a spent budget is waited out for the wait it named, a second at least and thirty seconds at most", async () => {
  for (const [after, waited] of [
    [null, 1_000],
    ["0", 1_000],
    ["3", 3_000],
    ["3600", RETRY_AFTER_MAX_MS],
    ["2592000", RETRY_AFTER_MAX_MS],
  ] as const) {
    const said = `Retry-After: ${after ?? "none"}`;
    named = after;
    asked = 0;
    const { result, unmount } = renderHook(() => useChecks(FILES, "index.html", true));
    await act(() => vi.advanceTimersByTimeAsync(CHECK_PAUSE_MS));
    await settled(() => asked);
    expect(asked, said).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(waited - 1));
    expect(asked, said).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(1));
    await settled(() => asked);
    expect(asked, said).toBe(2);
    expect(result.current.kind, said).toBe("checked");
    unmount();
  }
});

// AN ENGINE OLDER THAN THE CHECK ROUTE IS THE ENGINE'S 404 OR 405 ALONE: a
// gateway's says nothing of what the engine serves (`RestError.unanswered`),
// so the page is said unchecked by who answered and checked again on the next
// edit, never told the engine does not check pages.
// Mutation: read any 404 or 405 as no check route, and the gateway's page says
// the engine does not check pages.
test("a gateway's 404 or 405 to a check is no engine that does not check", async () => {
  for (const [answer, said] of [
    [
      () => new Response(JSON.stringify({ error: "not_found" }), { status: 404 }),
      "Something in front of the engine answered 404.",
    ],
    [
      () => new Response(JSON.stringify({ error: "method_not_allowed" }), { status: 405 }),
      "Something in front of the engine answered 405.",
    ],
    [
      () => engineJson({ error: "method_not_allowed" }, 405),
      "This engine does not check pages as you write. Previewing checks it.",
    ],
  ] as const) {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => answer()),
    );
    const { result, unmount } = renderHook(() => useChecks(FILES, "index.html", true));
    await act(() => vi.advanceTimersByTimeAsync(CHECK_PAUSE_MS));
    await settled();
    expect(result.current).toMatchObject({ kind: "unavailable", text: said });
    unmount();
  }
});
