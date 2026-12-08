/**
 * A bound on how often a case's fake engine is asked one question.
 *
 * The fake counts each read with `read()`, and once the count passes `most`
 * the `tripwire`, mounted in the screen's tree, throws while rendering. React
 * ends the render there and `act` hands the error to the case, so a screen that
 * asks once per render fails by its count at once, rather than spinning inside
 * `act` until the worker runs out of memory: a throw in the fake itself would
 * be caught by the read that asked, and the loop would go on. Within the bound
 * the tripwire never renders again.
 */

import { useSyncExternalStore, type ReactElement } from "react";

export interface ReadBound {
  /** Count one read. */
  read: () => void;
  /** How many reads have been counted. */
  reads: () => number;
  /** Mounted in the screen's tree, where it throws once the bound is passed. */
  tripwire: ReactElement;
}

export function readBound(what: string, most: number): ReadBound {
  let reads = 0;
  const heard = new Set<() => void>();
  const subscribe = (fn: () => void) => {
    heard.add(fn);
    return () => {
      heard.delete(fn);
    };
  };
  function Tripwire() {
    if (useSyncExternalStore(subscribe, () => reads > most)) {
      throw new Error(`${what} was read ${reads} times, past the ${most} this case makes`);
    }
    return null;
  }
  return {
    read: () => {
      reads++;
      for (const fn of heard) fn();
    },
    reads: () => reads,
    tripwire: <Tripwire />,
  };
}
