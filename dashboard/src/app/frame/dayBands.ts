/**
 * Rows in their given order, cut into one band per day.
 *
 * THE BAND'S KEY IS ITS LABEL, the date on the zone the reader chose
 * (`lib/prefs.ts`), so two rows share a band exactly when they would draw the
 * same heading, and a grid's time column stays a wall clock.
 */

import type { DataGridBand } from "@crewlethq/ui";
import { fmtDate } from "~/lib/format.ts";

export function dayBands<T>(rows: readonly T[], at: (row: T) => string): DataGridBand<T>[] {
  const bands: DataGridBand<T>[] = [];
  for (const row of rows) {
    const day = fmtDate(at(row));
    const last = bands[bands.length - 1];
    if (last && last.key === day) last.rows.push(row);
    else bands.push({ key: day, label: day, rows: [row] });
  }
  return bands;
}
