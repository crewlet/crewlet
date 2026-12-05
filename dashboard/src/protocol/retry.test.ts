/**
 * When to ask again: a `429`'s wait, read apart from an engine's hint.
 */

import { expect, test } from "vitest";

import { RETRY_AFTER_MAX_MS } from "../contract/retry.ts";
import { retryAfterMs, throttledWaitMs } from "./retry.ts";

// A BUDGET'S ZERO IS NOW, NONE IS THE CALLER'S, AND A WAIT IS BOUNDED AS A
// HINT IS, a month past 2^31-1 ms among them. Mutations: read it as a hint,
// and zero is never; drop the bound.
test("a 429's wait is its header in milliseconds, bounded, where zero is now and none is null", () => {
  expect(throttledWaitMs(null)).toBeNull();
  expect(throttledWaitMs(0)).toBe(0);
  expect(retryAfterMs(0), "a hint's zero, unlike a budget's").toBeNull();
  expect(throttledWaitMs(3)).toBe(3_000);
  expect(throttledWaitMs(RETRY_AFTER_MAX_MS / 1_000)).toBe(RETRY_AFTER_MAX_MS);
  expect(throttledWaitMs(3_600)).toBe(RETRY_AFTER_MAX_MS);
  expect(throttledWaitMs(2_592_000)).toBe(RETRY_AFTER_MAX_MS);
});
