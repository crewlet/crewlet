/**
 * A screen's time window as it holds it: `window=` read through the screen's
 * kept range (`lib/keptRange.ts`) and turned into the engine's two edges,
 * with the setter that moves it. The vocabulary it reads, every window and
 * edge, is `lib/range.ts`'s.
 *
 * APART FROM IT because Home's widgets read that vocabulary and hold no
 * window, and a module Home fetches comes with every part the app reaches of
 * it (`routes/home/board/registry.test.ts`).
 */

import { useCallback, useMemo } from "react";
import { useKeptRange } from "./keptRange.ts";
import {
  TODAY,
  bucketFor,
  isRange,
  parseWindow,
  stepOf,
  windowEdges,
  windowParam,
  type Offer,
  type TimeRange,
  type Window,
} from "./range.ts";

/**
 * `window=` as two instants, and the setter that moves it.
 *
 * `align` is what separates a chart from a list: a chart asks for edges on the
 * bucket it draws so the query changes once per column, and a list asks for
 * the clock so its newest row is the newest row.
 */
export function useTimeRange(now: number, offer: Offer, align = true): TimeRange {
  const { screen, ranges, custom, fallback, buckets, today, zone, customDays } = offer;
  // WHAT IS KEPT IS A NAMED WINDOW THIS SCREEN HAS, and never an interval:
  // see `lib/keptRange.ts`.
  const named = useCallback(
    (word: string) =>
      (ranges as readonly string[]).includes(word) || (today === true && word === TODAY),
    [ranges, today],
  );
  const [raw, setRaw] = useKeptRange("window", screen, fallback, named, "section");
  // Rebuilt from the fields rather than held by identity: every caller writes
  // its offer inline, so a new object arrives on every render and an offer in
  // the dependency list would rebuild the window on every one of them.
  const settled = useMemo(
    () => ({ screen, ranges, custom, fallback, buckets, today, zone, customDays }),
    [screen, ranges, custom, fallback, buckets, today, zone, customDays],
  );
  const window = parseWindow(raw, settled, now);
  const bucket = bucketFor(window, buckets);
  const step = align ? stepOf(bucket) : 0;
  // THE WINDOW AS A STRING is what the memo holds, because `parseWindow`
  // returns a fresh object for an interval and a dependency compared by
  // identity would rebuild on every render.
  const key = windowParam(window);
  // AND A RANGE'S ANCHOR IS THE CLOCK WHILE AN INTERVAL'S IS NOTHING. A
  // reader who named two instants asked for those instants, so the tick that
  // advances every other clock on the screen must not give this one a new
  // identity — which is what makes a custom window stable to link to and to
  // hold a query open on.
  const anchor = isRange(window) || window.today ? now : 0;
  return useMemo(() => {
    const w = parseWindow(key, settled, anchor);
    return {
      window: w,
      ...windowEdges(w, anchor, step, customDays ? { zone } : undefined),
      bucket,
      offer: settled,
      set: (next: Window) => setRaw(windowParam(next), isRange(next) || next.today === true),
    };
  }, [key, settled, anchor, step, bucket, setRaw, customDays, zone]);
}
