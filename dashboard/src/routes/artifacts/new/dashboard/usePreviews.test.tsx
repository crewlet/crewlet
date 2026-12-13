/**
 * The live rows New dashboard draws its figures from, over a fake engine that
 * answers the preview route: a read its budget turned away is asked again once
 * the wait it named is over, on the case's clock.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { RETRY_AFTER_MAX_MS } from "~/contract/retry.ts";
import type { DashboardEngineSource } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { settled } from "~/test/settle.ts";
import catalogue from "./testdata/catalogue.json";
import type { DraftDataset } from "./model.ts";
import { usePreviews } from "./usePreviews.ts";

const SOURCE = (catalogue as DashboardEngineSource[])[0]!;
const DATASET: DraftDataset = { key: SOURCE.name, source: SOURCE, args: {}, title: SOURCE.name };

/** How many times the preview route was asked. */
let asked: number;
/** The `Retry-After` the budget's refusal of the first read names, or null for none. */
let named: string | null;
/** Whether the engine wrote the first read's refusal, or a gateway did. */
let marked: boolean;
/** The first read's refusal: the read budget's 429, or a 503 of a node not answering yet. */
let refusal: 429 | 503;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  asked = 0;
  marked = true;
  refusal = 429;
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      asked++;
      if (asked === 1) {
        const headers: Record<string, string> = named === null ? {} : { "Retry-After": named };
        if (refusal === 503) {
          return engineJson({ error: "unavailable", message: "Not yet." }, 503, headers);
        }
        return marked
          ? engineJson({ error: "read_budget", detail: "slow down" }, 429, headers)
          : new Response(JSON.stringify({ error: "read_budget" }), { status: 429, headers });
      }
      return engineJson(
        {
          source: SOURCE.name,
          status: "ready",
          as_of: "2026-10-18T10:00:00Z",
          table: { columns: SOURCE.columns, key: SOURCE.key, rows: [] },
        },
        200,
      );
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

// A READ THE BUDGET TURNED AWAY WAITS THE WAIT IT NAMED, a second at least
// and thirty seconds at most (`throttledWaitMs`). A zero, or no header, asked
// again at once meets the same refusal; an hour unbounded holds the figures
// for the hour, and a month, past 2^31-1 ms, fires the timer at once: a read
// every millisecond the budget is spent. Mutations: drop the floor; wait the
// header unbounded.
test("a read the budget turned away is asked again after the wait it named, a second at least and thirty seconds at most", async () => {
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
    const { result, unmount } = renderHook(() => usePreviews([DATASET]));
    await settled(() => asked);
    expect(asked, said).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(waited - 1));
    expect(asked, said).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(1));
    await settled(() => asked);
    expect(asked, said).toBe(2);
    expect(result.current.states.get(DATASET.key)?.answer?.status, said).toBe("ready");
    unmount();
  }
});

// A GATEWAY'S 429 NAMING THE CODE IS NO BUDGET OF THE ENGINE'S that refills
// ([RestError.unanswered]): the read is said unread, not held and asked again
// on the gateway's word. Mutation: read the code without the mark, and the
// gateway's 429 is asked again.
test("a gateway's 429 naming the read budget is a read that did not load, not a budget that refills", async () => {
  marked = false;
  named = "3";
  const { result, unmount } = renderHook(() => usePreviews([DATASET]));
  await settled(() => asked);
  await act(() => vi.advanceTimersByTimeAsync(RETRY_AFTER_MAX_MS));
  await settled(() => asked);
  expect(asked).toBe(1);
  expect(result.current.states.get(DATASET.key)?.failure).not.toBeNull();
  unmount();
});

// A READ ITS 503 NAMED A WAIT FOR is asked again once the wait is out, as a
// board's dataset is, and not before; read once, the figure said its rows
// could not be read while the engine had said when they could. A 503 naming
// none is said at once. Mutation: wait out the read budget's refusal alone.
test("a read the engine refused naming a wait is asked again once it is out, and one naming none is said", async () => {
  refusal = 503;
  named = "2";
  const first = renderHook(() => usePreviews([DATASET]));
  await settled(() => asked);
  expect(first.result.current.states.get(DATASET.key)?.failure ?? null).toBeNull();
  await act(() => vi.advanceTimersByTimeAsync(1_999));
  expect(asked).toBe(1);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await settled(() => asked);
  expect(asked).toBe(2);
  expect(first.result.current.states.get(DATASET.key)?.answer?.status).toBe("ready");
  first.unmount();

  asked = 0;
  named = "0";
  const second = renderHook(() => usePreviews([DATASET]));
  await settled(() => asked);
  await act(() => vi.advanceTimersByTimeAsync(RETRY_AFTER_MAX_MS));
  await settled(() => asked);
  expect(asked).toBe(1);
  expect(second.result.current.states.get(DATASET.key)?.failure).not.toBeNull();
  second.unmount();
});
