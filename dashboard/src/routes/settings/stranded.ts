/**
 * Which of the agents that no live node takes (`GET /fleet`'s `unplaceable`) need somebody, as the Nodes page
 * and Home count them.
 */

import type { UnplaceableSeat } from "~/protocol/index.ts";

/** Those that no live node can run: not one that waits for a node to take agents again, which passes by itself. */
export const strandedOf = (seats: readonly UnplaceableSeat[] = []) =>
  seats.filter((s) => !s.closed);
