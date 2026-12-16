/**
 * What a fleet answer is missing, read from the `coverage` it carries
 * (`contract/coverage.ts`, whose doc says why an answer can be short a node):
 * each node it was assembled without, once, and whether the roster itself
 * could not be read.
 *
 * Read for the note a screen draws under its answer
 * (`components/CoverageNote.tsx`) and for the line a Home widget adds to its
 * gaps (`routes/home/board/kit.tsx`), and apart from the note because a
 * module Home fetches comes with every part the app reaches of it
 * (`routes/home/board/registry.test.ts`).
 */

import type { Coverage } from "~/contract/coverage.ts";

/** One node an answer was assembled without, and why. */
export interface MissingNode {
  id: string;
  error: string;
}

/**
 * The nodes absent from any of these answers, each once, in id order — and
 * whether the roster itself could not be read, which is incompleteness with
 * no node to name.
 */
export function missingFrom(coverages: readonly (Coverage | null | undefined)[]): {
  nodes: MissingNode[];
  incomplete: boolean;
} {
  const byId = new Map<string, MissingNode>();
  let incomplete = false;
  for (const c of coverages) {
    if (!c) continue;
    if (!c.complete) incomplete = true;
    for (const n of c.nodes ?? []) {
      if (!n.answered && !byId.has(n.id)) byId.set(n.id, { id: n.id, error: n.error });
    }
  }
  return {
    nodes: [...byId.values()].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)),
    incomplete,
  };
}
