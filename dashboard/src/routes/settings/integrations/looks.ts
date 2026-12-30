/**
 * Waiting for the look at an app that a check asked for.
 *
 * THE ENGINE ANSWERS A CHECK BEFORE THE APP DOES: an app that is silent keeps one
 * for a minute or more, which no request waits out. It answers with the look the
 * check was asked for over, and the check has ended once the app's row has another,
 * whichever node made it.
 */

import { useCallback, useEffect, useRef } from "react";
import type { IntegrationRow } from "~/contract/integrations.ts";
import { CHECK_BOUND_MS } from "~/contract/setup.ts";

/** When something was last looked at, as the engine wrote it; null where it never was. */
export type Look = string | null;

/** The look a surface's row holds. */
export const lookOf = (row: IntegrationRow | undefined): Look =>
  row?.reconcile?.last_attempt_at ?? null;

interface Waiting {
  /** Reads the rows as they stand now. */
  read: () => void;
  bound: ReturnType<typeof setTimeout>;
}

/**
 * useLooked answers with a wait for one surface's next look: true once its row
 * holds one that is none of `over`, or is gone, false once {@link CHECK_BOUND_MS} is
 * over without. The rows are the caller's to read again meanwhile.
 *
 * `over` IS A LIST, never a comparison of two instants: each node writes its own
 * clock's, so a later look may be written as the earlier one.
 */
export function useLooked(
  rows: ReadonlyMap<string, IntegrationRow>,
): (key: string, over: readonly Look[]) => Promise<boolean> {
  const now = useRef(rows);
  const waiting = useRef(new Set<Waiting>());

  useEffect(() => {
    now.current = rows;
    for (const one of [...waiting.current]) one.read();
  }, [rows]);

  // Nobody waits for a look on a page that has gone.
  useEffect(() => {
    const all = waiting.current;
    return () => {
      for (const one of all) clearTimeout(one.bound);
      all.clear();
    };
  }, []);

  return useCallback(
    (key, over) =>
      new Promise((resolve) => {
        const one: Waiting = {
          read: () => {
            const row = now.current.get(key);
            if (!row || !over.includes(lookOf(row))) end(true);
          },
          bound: setTimeout(() => end(false), CHECK_BOUND_MS),
        };
        const end = (looked: boolean) => {
          clearTimeout(one.bound);
          waiting.current.delete(one);
          resolve(looked);
        };
        waiting.current.add(one);
        one.read();
      }),
    [],
  );
}
