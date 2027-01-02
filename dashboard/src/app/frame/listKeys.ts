/**
 * `j`, `k` and Enter over the rows of a list that is not a grid: rows a container draws under
 * `data-key`, each with its link marked `data-list-link`. One list on a screen drives the keys,
 * the one the reader last pointed at or focused, as the kit decides it for its grids.
 */

import { useCallback, useEffect, useState, type RefObject } from "react";
import { useDataGridDriving } from "@crewlethq/ui";
import { useKeymap } from "../keymap.ts";

/** The row element a container draws under a key: any element, an `li` or a table's `tr`. */
function rowIn(root: HTMLElement | null, key: string): HTMLElement | null {
  if (!root) return null;
  for (const el of root.querySelectorAll<HTMLElement>("[data-key]")) {
    if (el.getAttribute("data-key") === key) return el;
  }
  return null;
}

/** j, k and Enter over rows a container draws, the list the reader last pointed at or focused. */
export function useListKeys(opts: {
  root: RefObject<HTMLElement | null>;
  keys: readonly string[];
  onOpen?: (key: string, e: KeyboardEvent) => void;
  /** Take part in the keys only once claimed, so another list drives them on landing. */
  onceClaimed?: boolean;
}): { cursor: string | null; claim: () => void; focusRow: (key: string) => void } {
  const { root, keys, onOpen, onceClaimed = false } = opts;
  const [held, setHeld] = useState<string | null>(null);
  const [claimed, setClaimed] = useState(false);
  // BY KEY, so a row gained at the top keeps the reader on theirs; a key that left is none.
  const cursor = held !== null && keys.includes(held) ? held : null;
  const drivable = keys.length > 0;
  const { driving, claim: claimKeys } = useDataGridDriving(drivable && (!onceClaimed || claimed));
  const claim = useCallback(() => {
    setClaimed(true);
    claimKeys();
  }, [claimKeys]);

  const focusRow = useCallback(
    (key: string) => {
      const row = rowIn(root.current, key);
      if (!row) return;
      const target = row.querySelector<HTMLElement>("[data-list-link]") ?? row;
      target.focus({ preventScroll: true });
      target.scrollIntoView({ block: "nearest" });
    },
    [root],
  );

  const step = (by: number) => {
    if (keys.length === 0) return;
    const from = cursor === null ? -1 : keys.indexOf(cursor);
    const next = keys[Math.max(0, Math.min(keys.length - 1, from + by))]!;
    setHeld(next);
    focusRow(next);
  };

  // A POINTER OR FOCUS INSIDE says which list the reader is in; focus also moves the cursor.
  useEffect(() => {
    const el = root.current;
    if (!el || !drivable) return undefined;
    const onFocus = (e: FocusEvent) => {
      claim();
      const row = (e.target as Element | null)?.closest<HTMLElement>("[data-key]");
      if (row && el.contains(row)) setHeld(row.getAttribute("data-key"));
    };
    el.addEventListener("focusin", onFocus);
    el.addEventListener("pointerdown", claim);
    return () => {
      el.removeEventListener("focusin", onFocus);
      el.removeEventListener("pointerdown", claim);
    };
  }, [root, claim, drivable]);

  useKeymap({
    "list.next": { run: () => step(1), when: driving },
    "list.previous": { run: () => step(-1), when: driving },
    // FOCUS ON THE ROW'S LINK leaves Enter to the browser (lib/keys.ts); this is Enter elsewhere.
    "list.open": {
      when: driving && cursor !== null,
      run: (e) => {
        if (cursor === null) return;
        const event = e as KeyboardEvent;
        const modified = event.metaKey || event.ctrlKey || event.shiftKey || event.altKey;
        // A MODIFIED ENTER is the link's, as a modified click is: a new tab or window.
        if (onOpen && !modified) {
          onOpen(cursor, event);
          return;
        }
        const link = rowIn(root.current, cursor)?.querySelector("a[data-list-link]");
        link?.dispatchEvent(
          new MouseEvent("click", {
            bubbles: true,
            cancelable: true,
            metaKey: event.metaKey,
            ctrlKey: event.ctrlKey,
            shiftKey: event.shiftKey,
            altKey: event.altKey,
          }),
        );
      },
    },
  });

  return { cursor, claim, focusRow };
}
