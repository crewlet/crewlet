/**
 * [runOutConfirmWaits] (`settle.ts`) on a press whose re-asks never come: it
 * gives up in its own words, rather than move the clock until the case's bound
 * fails it in the runner's.
 */
import { expect, onTestFinished, test, vi } from "vitest";
import { CONFIRM_ASKS } from "~/protocol/act.ts";
import { runOutConfirmWaits, SENDS_UNCONFIRMED, UNDECIDED_WAIT_MS } from "./settle.ts";

// ON A CLOCK ONLY THE HELPER MOVES, a press sent once whose re-asks never
// come: the helper names the count it saw, and gives up only once the clock
// has run every re-ask's wait. Mutations: never give up, and the case runs
// into its bound; give up before the re-asks' waits have run, and it fails.
test("a press whose re-asks never come is given up on in runOutConfirmWaits' own words", async () => {
  vi.useFakeTimers();
  onTestFinished(() => {
    vi.useRealTimers();
  });
  const start = Date.now();
  await expect(runOutConfirmWaits(() => 1, SENDS_UNCONFIRMED)).rejects.toThrow(
    `runOutConfirmWaits: 1 requests, want ${SENDS_UNCONFIRMED}`,
  );
  expect(Date.now() - start).toBeGreaterThanOrEqual(CONFIRM_ASKS * UNDECIDED_WAIT_MS);
});
