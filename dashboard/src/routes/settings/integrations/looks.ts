/**
 * Waiting for the look at an app that a check asked for.
 *
 * THE ENGINE ANSWERS A CHECK BEFORE THE APP DOES: an app that is silent keeps one
 * for a minute or more, which no request waits out. It answers since when a look is the
 * one asked for, and the check has ended once the app's row has such a look, whichever
 * node made it. One that was at work already doesn't end it: it may have read the app
 * before the person put it right.
 */

import { useCallback, useEffect, useRef } from "react";
import type { IntegrationRow } from "~/contract/integrations.ts";
import { CHECK_BOUND_MS } from "~/contract/setup.ts";

/** Whether a surface was looked at since an instant, by when its last look began. */
const lookedSince = (row: IntegrationRow, since: string) =>
  Date.parse(row.reconcile?.last_attempt_at ?? "") >= Date.parse(since);

interface Waiting {
  /** Reads the rows as they stand now. */
  read: () => void;
  bound: ReturnType<typeof setTimeout>;
}

/**
 * useLooked answers with a wait for a look at one surface: true once its row holds one
 * that began at `since` or later, or is gone, false once {@link CHECK_BOUND_MS} is over
 * without. The rows are the caller's to read again meanwhile.
 */
export function useLooked(
  rows: ReadonlyMap<string, IntegrationRow>,
): (key: string, since: string) => Promise<boolean> {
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
    (key, since) =>
      new Promise((resolve) => {
        const one: Waiting = {
          read: () => {
            const row = now.current.get(key);
            if (!row || lookedSince(row, since)) end(true);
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
