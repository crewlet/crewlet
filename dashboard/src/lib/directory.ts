/**
 * Who holds each human seat of the running company (`GET /iam/seats`), as
 * every screen that draws a seat reads it: the org chart, a seat's peek and
 * page, the org builder, Settings › Access and Home's Settings widget.
 *
 * READ WHERE IT IS DRAWN, AND HEARD EVERYWHERE IT IS. The chart, the peek
 * beside it and a seat's page each read the listing for themselves
 * ([useHumanSeats]), because each is drawn without the others; a write made
 * from any one of them is announced ([directoryMoved]) and every listing on
 * the page reads again. EVERY SIGNED-IN READER reads the listing — who holds
 * each human seat is part of the org chart, the overview — and the engine
 * masks it per reader: the holder's name and kind to everybody, their login,
 * account and stage to an admin and to the holder, an open invitation to an
 * admin alone.
 *
 * APART FROM THE WRITES (`components/people.tsx`), which only the screens that
 * offer them draw: Home reads the listing, and a module Home fetches comes
 * with every part the app reaches of it (`routes/home/board/registry.test.ts`).
 */

import { useCallback, useEffect } from "react";
import type { HumanSeat, HumanSeatsAnswer } from "~/contract/identity.ts";
import { useRest, type RestOptions, type RestResult } from "~/lib/useRest.ts";
import { rest } from "~/protocol/index.ts";

/**
 * How every read of the directory is kept current.
 *
 * The directory moves on an administrator's gesture and a node's Tier A at a
 * restart: a minute is soon enough to see a `crewlet iam` run in another
 * terminal land, and these surfaces are read, not watched. The tab coming back
 * asks at once, which is where somebody who just ran the command is looking;
 * a gesture made on this page is heard at once ([directoryMoved]).
 */
export const DIRECTORY_READ: RestOptions = { pollMs: 60_000, refetchOnFocus: true };

/**
 * Where a directory write is announced to every seat listing on the page.
 *
 * ONE ANSWER, SEVERAL READERS: the chart and the peek beside it each hold a
 * reading of `/iam/seats`, and an invitation sent from the peek re-read by the
 * peek alone said "Invited" beside a card still saying "Vacant" until the
 * chart's next poll.
 */
const directoryWrites = new EventTarget();

/** Tell every directory reading on the page that the directory may have moved. */
export function directoryMoved(): void {
  directoryWrites.dispatchEvent(new Event("moved"));
}

/**
 * Run `heard` whenever a write anywhere on the page may have moved the
 * directory ([directoryMoved]), while `enabled`. People and the
 * person peek beside it are two trees, and a removal made in the peek left
 * the list it was opened from naming the person until its next poll.
 */
export function useDirectoryMoved(heard: () => void, enabled = true): void {
  useEffect(() => {
    if (!enabled) return;
    directoryWrites.addEventListener("moved", heard);
    return () => directoryWrites.removeEventListener("moved", heard);
  }, [enabled, heard]);
}

/**
 * Every human seat of the running company and what holds it (`GET /iam/seats`),
 * or — `enabled` false — nothing asked at all.
 *
 * EVERY SIGNED-IN READER may ask it (`iam.seats.read`): the engine masks each
 * holder per reader — a name and a kind to everybody, the account to an admin
 * and the holder — so a caller passes `enabled` as "somebody has answered"
 * (`!viewer.asking && !viewer.anonymous`), never a permission. Every listing
 * hears a write made anywhere on the page ([directoryMoved]) and reads again,
 * quietly.
 */
export function useHumanSeats(enabled: boolean): RestResult<HumanSeat[]> {
  const seats = useRest(
    enabled ? "/iam/seats" : null,
    async (signal) => {
      const answer = (await rest.get("/iam/seats", signal)) as HumanSeatsAnswer | null;
      return answer?.seats ?? [];
    },
    DIRECTORY_READ,
  );
  const { reload } = seats;
  useDirectoryMoved(
    useCallback(() => void reload({ quiet: true }), [reload]),
    enabled,
  );
  return seats;
}
