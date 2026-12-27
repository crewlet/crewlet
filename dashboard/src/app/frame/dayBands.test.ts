/**
 * A list's day headings: one per day of the rows, in the rows' own order, each
 * cut where the reader's chosen zone turns the day.
 */

import { afterEach, expect, test } from "vitest";
import { fmtDate } from "~/lib/format.ts";
import { pinZoneForTest } from "~/lib/prefs.ts";
import { dayBands } from "./dayBands.ts";

afterEach(() => pinZoneForTest(""));

/** The instants under each heading, as the hour each is at. */
const cut = (...ats: string[]) =>
  dayBands(ats, (at) => at).map((band) => band.rows.map((at) => at.slice(11, 13)));

test("rows are cut into one band per day, in the order given", () => {
  expect(cut("2026-09-28T10:00:00Z", "2026-09-28T09:00:00Z", "2026-09-27T09:00:00Z")).toEqual([
    ["10", "09"],
    ["09"],
  ]);
});

// THE SUITE RUNS IN BERLIN (vitest.config.ts), and at UTC+14 the first two instants are two
// days that Berlin has as one, and the last two are one that Berlin has as two. Mutation: cut
// by the browser's own day (`getDate`), and both are wrong under headings that name the zone's.
test("a heading is cut on the reader's chosen zone, never the browser's", () => {
  pinZoneForTest("Pacific/Kiritimati");
  expect(cut("2026-09-14T09:00:00Z", "2026-09-14T11:00:00Z", "2026-09-15T05:00:00Z")).toEqual([
    ["09"],
    ["11", "05"],
  ]);
});

// WHAT ROWS ARE GROUPED ON IS WHAT THE HEADING SAYS, whatever shape a date takes.
test("a band's key is the heading it draws", () => {
  pinZoneForTest("Pacific/Kiritimati");
  const at = "2026-09-14T11:00:00Z";
  const [band] = dayBands([at], (row) => row);
  expect(band?.label).toBe(fmtDate(at));
  expect(band?.key).toBe(band?.label);
});
