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

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  asked = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      asked++;
      if (asked === 1) {
        return engineJson(
          { error: "read_budget", detail: "slow down" },
          429,
          named === null ? {} : { "Retry-After": named },
        );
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
