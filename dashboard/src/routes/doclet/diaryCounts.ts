/**
 * Why a diary row carries no count, in the words the Diaries screen and Home
 * both say.
 *
 * A MODULE OF ITS OWN, never exported from `Diaries.tsx`: Home's board
 * (`routes/home/board/registry.tsx`) loads every widget module with Home, so
 * the Doclet widget that took this from the screen fetched the Diaries screen
 * on every visit to Home.
 */

import type { MemoryOverviewSeat } from "~/contract/memory.ts";

/** Why a row carries no count: nobody holds the seat, or its holder did not say. */
export function uncounted(row: MemoryOverviewSeat): string | null {
  if (row.held_by === "none") return "Not running on any node";
  if (row.unavailable) return `Not answered: ${row.unavailable}`;
  return null;
}
