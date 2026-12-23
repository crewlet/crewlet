/**
 * The event log's windows, and the address that narrows it to one object: a
 * meet's rows or a trace's, for whatever draws that object to open.
 */

import type { Range } from "./range.ts";

/**
 * Every named window the log offers, shortest first.
 *
 * `1h` is the short end because that is where the minute bucket stops being
 * drawable — sixty bars — and the long end is `30d` because that is
 * `store.EventHistory`'s own default: a `90d` offer would be a window two
 * thirds of which can never have rows in it. The engine reports its actual
 * floor (`event_history_seconds`) and the log's footer says what it reported;
 * this is a fixed vocabulary of windows rather than a claim about retention.
 */
export const LOG_RANGES = ["1h", "6h", "1d", "7d", "30d"] as const satisfies readonly Range[];

/** The widest of them: all the log keeps. */
const WHOLE_LOG = LOG_RANGES[LOG_RANGES.length - 1]!;

/**
 * The log narrowed to one object, over ALL it keeps, said in the address: one
 * naming no window opens on the window its reader last chose there, a day
 * where they never chose (`lib/keptRange.ts`), so a link to anything older
 * opened on an empty log.
 */
export function eventLogOf(object: { meet: string } | { trace: string }): {
  path: string[];
  query: Record<string, string>;
} {
  return { path: ["live", "events"], query: { ...object, window: WHOLE_LOG } };
}
