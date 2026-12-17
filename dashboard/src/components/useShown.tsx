/**
 * A list's first rows, and the button that shows the rest: a glance on the
 * page, every row a press away.
 */

import { useId, useState, type ReactNode } from "react";
import { Button, shownBeforeOverflow } from "@crewlethq/ui";

/**
 * The rows of a list to draw, at most `first` of them until a reader asks for
 * the rest; the button that asks, null where none are hidden; and the id the
 * list they grow takes. ONE ROW MORE IS DRAWN, never folded: a button the size
 * of the row it hides saves nothing (the kit's `shownBeforeOverflow`).
 */
export function useShown<T>(
  rows: readonly T[],
  first: number,
): { rows: readonly T[]; more: ReactNode; listID: string } {
  const [all, setAll] = useState(false);
  // THE LIST THE BUTTON GROWS, named, and whether it has: a reader hears
  // "expanded" and which list, not only a count.
  const listID = useId();
  const hidden = rows.length - shownBeforeOverflow(rows.length, first);
  return {
    listID,
    rows: all ? rows : rows.slice(0, rows.length - hidden),
    more:
      hidden > 0 ? (
        <Button
          size="small"
          variant="ghost"
          aria-expanded={all}
          aria-controls={listID}
          onClick={() => setAll(!all)}
        >
          {all ? "Show fewer" : `Show ${hidden} more`}
        </Button>
      ) : null,
  };
}
