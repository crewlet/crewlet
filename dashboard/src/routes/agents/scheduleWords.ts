/**
 * Where a schedule is declared, in the words its screen and Home both say.
 *
 * A MODULE OF ITS OWN, never exported from `Schedules.tsx`: Home's board
 * (`routes/home/board/registry.tsx`) loads every widget module with Home, so
 * the Agents widget that took this from the screen fetched the whole
 * Schedules screen on every visit to Home.
 */

import type { SeatBadge } from "~/lib/seats.ts";

/** Who a handle is: its seat's name and kind, off the chart the page holds. */
export type Who = (handle: string) => SeatBadge;

/**
 * Where a schedule is declared, in the reader's words: "Seat · Agent PM" for a
 * role's schedule, "Unit · Core" for a unit's.
 *
 * ONE PHRASE FOR THE EYEBROW AND THE DEFINITION. The eyebrow drew the address
 * (`role:agent-pm`) in the mono face, a line above a definition that said the
 * same scope by name — a seat is named, never shown by its handle.
 */
export function scopeLabel(scopeType: string, name: string, who: Who): string {
  return scopeType === "role" ? `Seat · ${who(name).name}` : `Unit · ${name}`;
}
