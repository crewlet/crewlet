/**
 * When who reads a turn is told of a hold of its seat's browser that a panel
 * saw end. Which answers end one is `watch.test.tsx`'s, and what the turn's
 * page asks then `TurnScreen.test.tsx`'s.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { BROWSER_HOLD_REPORT_WAIT_MS } from "~/contract/browser.ts";
import { holdSeenToEnd, onHoldRecordDue, type HoldKey } from "./holdEnds.ts";

const HOLD: HoldKey = { launchId: "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60", epoch: 3 };

/** How long past its end a hold's record is due: the engine's wait, and two seconds. */
const DUE = BROWSER_HOLD_REPORT_WAIT_MS + 2_000;

let leaving: (() => void)[] = [];

beforeEach(() => void vi.useFakeTimers());
afterEach(() => {
  for (const leave of leaving) leave();
  leaving = [];
  // The waits are the module's, so one left running would reach the next case.
  vi.runAllTimers();
  vi.useRealTimers();
});

/** Reads turnId from now on: what it is told, and how it stops. */
function read(turnId: string): { told: HoldKey[]; leave: () => void } {
  const told: HoldKey[] = [];
  const leave = onHoldRecordDue(turnId, (hold) => told.push(hold));
  leaving.push(leave);
  return { told, leave };
}

// THE RECORD IS ON ITS WAY, NOT THERE, AS THE HOLD ENDS: the engine waits for
// the box's report of it first.
//
// Mutations, each red: tell as the hold ends; tell as the engine's wait does.
test("a turn's reader is told of a hold once its record is due, and not before", () => {
  const { told } = read("turn-7");
  holdSeenToEnd("turn-7", HOLD);
  vi.advanceTimersByTime(DUE - 1);
  expect(told).toEqual([]);
  vi.advanceTimersByTime(1);
  expect(told).toEqual([HOLD]);
  vi.advanceTimersByTime(2 * DUE);
  expect(told, "told once").toEqual([HOLD]);
});

// THE PANEL AND THE TRACE NEED NOT BE ON ONE PAGE: a turn opened while the
// record is on its way is told as it lands.
//
// Mutation: tell those alone who read the turn as the hold ended.
test("a turn opened while the wait runs is told as it passes", () => {
  holdSeenToEnd("turn-7", HOLD);
  vi.advanceTimersByTime(DUE - 1);
  const { told } = read("turn-7");
  vi.advanceTimersByTime(1);
  expect(told).toEqual([HOLD]);
});

// THE END SEEN LAST IS THE ONE A RECORD FOLLOWS: a seat that moves to another
// node shows its browser free until that node has read the hold.
//
// Mutation: keep the first wait.
test("a hold seen to end again is told of once, its wait from the last", () => {
  const { told } = read("turn-7");
  holdSeenToEnd("turn-7", HOLD);
  vi.advanceTimersByTime(DUE - 1);
  holdSeenToEnd("turn-7", HOLD);
  vi.advanceTimersByTime(DUE - 1);
  expect(told).toEqual([]);
  vi.advanceTimersByTime(1);
  expect(told).toEqual([HOLD]);
});

// EACH READER, ITS OWN TURN'S HOLDS, EVERY ONE, WHILE IT READS: a turn's page
// and its rail can read one turn at once. A launch counts its holds from 1, so
// two launches' first holds are two holds.
//
// Mutations, each red: tell whoever reads any turn; tell one that has left;
// tell only the first reader of a turn; count the holds of one launch as one;
// key a hold by its epoch alone.
test("a reader is told of every hold of its own turn's, until it leaves", () => {
  const own = read("turn-7");
  const beside = read("turn-7");
  const other = read("turn-8");
  const left = read("turn-7");
  const next = { ...HOLD, epoch: 4 };
  const relaunched = { launchId: "0b1c5d77-9a3e-4a0e-bb1c-5f2e8d6a4c11", epoch: 3 };
  holdSeenToEnd("turn-7", HOLD);
  holdSeenToEnd("turn-7", next);
  holdSeenToEnd("turn-7", relaunched);
  left.leave();
  vi.advanceTimersByTime(DUE);
  expect([own.told, beside.told, other.told, left.told]).toEqual([
    [HOLD, next, relaunched],
    [HOLD, next, relaunched],
    [],
    [],
  ]);
});
