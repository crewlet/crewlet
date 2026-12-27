/**
 * The meets a seat called or was called to, the most recently active first: what it
 * settled live with its colleagues, each row opening the meet, where whoever may steer
 * the seat may say something while it is open.
 *
 * PART OF ITS TRAIL, as its turns are (`meets{seat}`, `audit.seat.read`), so the tab
 * draws it only for a reader who may read that: an admin, or whoever leads the seat.
 * A lead finds a meet here: the list of every seat's is an admin's.
 */

import { useState } from "react";
import { Button, Callout, Card } from "@crewlethq/ui";
import { QueryState } from "~/components/common.tsx";
import { MeetsGrid } from "~/routes/live/MeetsGrid.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import type { Seat } from "~/lib/seats.ts";
import { seatSectionId } from "./profile.ts";

/** As often as the turns above it are read again: a push names a meet and never its seats. */
const SEAT_MEETS_POLL_MS = 20_000;

/** How many it opens on: a busy seat meets dozens of times a week, over its memory below. */
const SEAT_MEETS = 10;

export function SeatMeets({ seat, now }: { seat: Seat; now: number }) {
  const [all, setAll] = useState(false);
  const list = useQuery(
    "meets",
    { seat: seat.handle, state: "all", ...(all ? {} : { limit: SEAT_MEETS }) },
    { enabled: seat.handle !== "", pollMs: SEAT_MEETS_POLL_MS },
  );
  const rows = list.data?.meets ?? [];
  const more = list.data?.truncated === true;
  return (
    <Card padding="none" id={seatSectionId("meets")} className="prof-section-mark">
      <Card.Header
        count={list.data?.available ? `${rows.length}${more ? "+" : ""}` : undefined}
        subtitle="Newest first, closed ones for a week"
      >
        <Card.Title as="h3">Meets</Card.Title>
      </Card.Header>
      {list.data?.available === false ? (
        <Callout variant="neutral">Can’t read meets from this node right now.</Callout>
      ) : (
        <QueryState error={list.error} refusal={list.refusal} loading={false}>
          <MeetsGrid
            name="prof-meets"
            loading={list.loading && !list.data}
            rows={rows}
            now={now}
            empty={{
              title: "No meets in the record for this seat",
              hint: "One appears when it settles something live with its colleagues.",
            }}
          />
        </QueryState>
      )}
      {more && !all && (
        <footer className="panel-foot">
          <Button size="small" variant="secondary" onClick={() => setAll(true)}>
            Show more meets
          </Button>
        </footer>
      )}
    </Card>
  );
}
