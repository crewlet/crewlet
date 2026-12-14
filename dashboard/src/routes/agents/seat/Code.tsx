/**
 * What a seat does on Gitlet — an agent's or a person's: the
 * changes it owns that are still open, the reviews asked of it, the reviews it
 * gave, and, for an agent, what its days counted.
 *
 * FOUR READS, EACH THE ENGINE'S OWN QUESTION, held to the reader's grant on
 * every repository it names, so a repository the reader may not read is
 * simply not in its rows:
 *
 * - its OPEN changes, `code_changes?owner=&state=open` — the owner listing's
 *   index walks one state at a time (an owner alone narrows no walk, so the
 *   engine lists an owner's changes in a state, never in every one), so the
 *   tab lists the open ones and Gitlet › Changes, narrowed to the owner, is
 *   where the other states are;
 * - the reviews ASKED of it, `code_changes?needs=review&reviewer=`: the live
 *   changes whose ask of it stands;
 * - the reviews it GAVE, `code_reviews?reviewer=`, newest first;
 * - and, for an agent seat, the counters its replicated usage days carry over
 *   the Overview's week (`seat_activity`: `changes_opened`, `reviews_given`,
 *   `findings_received` — the last counted on the OWNER of the changes the
 *   findings were raised on, never on the reviewer). A person's openings and
 *   reviews count on no seat's day, so a human seat's tab draws none.
 *
 * MOUNTED ONLY FOR A READER HOLDING GITLET (ADR-0110): the engine refuses the
 * code questions to anybody else, so the seat page draws the app's lock in
 * this block's place and asks none of the three (`Seat.tsx`).
 *
 * COUNTS ARE NOT QUALITY. The three figures say how much happened, as the
 * Overview's turn tiles do; a reader judging a seat's work reads its reviews
 * and the changes' readiness, which are a click away.
 */

import { Card, EMPTY_VALUE, StatCard, StatGroup } from "@crewlethq/ui";
import { QueryState } from "~/components/common.tsx";
import { fmtCount } from "~/lib/format.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { Seat } from "~/lib/seats.ts";
import { ChangeList, ReviewList } from "~/routes/gitlet/ChangeList.tsx";
import { CODE_LIST_POLL_MS } from "~/routes/gitlet/listPoll.ts";
import { changesHref } from "~/routes/gitlet/paths.ts";
import { ACTIVITY_DAYS } from "./Overview.tsx";

/**
 * The seat's code: its open changes, the reviews asked of it and those it gave.
 * The first two follow the push for the seat's record (`refetchOnInboxOf`):
 * a change of theirs merging or turning, and a review asked of them, each
 * write them a code notice. A seat the tab does not watch gets no frame.
 */
export function SeatCode({ seat, human }: { seat: Seat; human: boolean }) {
  const handle = seat.handle;
  return (
    <div className="col gap-4">
      {!human && <CodeCounters handle={handle} />}
      <Card padding="none">
        <Card.Header
          actions={
            <a className="t-link" href={changesHref({ owner: handle })}>
              Open in Gitlet
            </a>
          }
        >
          <Card.Title as="h3">Open changes</Card.Title>
        </Card.Header>
        <ChangeList
          params={{ owner: handle, state: "open" }}
          enabled={handle !== ""}
          refetchOnInboxOf={handle}
          empty={{
            title: "No open change",
            hint: human
              ? "A change they open, from a push or from their assistant, is listed here until it merges or closes."
              : "A change this seat opens with code_open_change, or from its executor, is listed here until it merges or closes.",
          }}
        />
      </Card>
      <Card padding="none">
        <Card.Header
          actions={
            <a className="t-link" href={changesHref({ needs: "review", reviewer: handle })}>
              Open in Gitlet
            </a>
          }
        >
          <Card.Title as="h3">Reviews asked</Card.Title>
        </Card.Header>
        <ChangeList
          params={{ needs: "review", reviewer: handle }}
          enabled={handle !== ""}
          refetchOnInboxOf={handle}
          name="Reviews asked"
          empty={{
            title: "No review asked",
            hint: human
              ? "A change asking their review is listed here until they give it, or it merges or closes."
              : "A change asking this seat's review is listed here until it gives it, or the change merges or closes.",
          }}
        />
      </Card>
      <Card padding="none">
        <Card.Header>
          <Card.Title as="h3">Reviews given</Card.Title>
        </Card.Header>
        <ReviewList
          reviewer={handle}
          empty={{
            title: "No reviews given",
            hint: "Every review this seat gives a change is listed here, newest first.",
          }}
        />
      </Card>
    </div>
  );
}

/**
 * The seat's week on Gitlet, from the same `seat_activity` answer the
 * Overview's tiles read — the same question with the same parameters, so the
 * two tabs share one read rather than asking twice.
 */
function CodeCounters({ handle }: { handle: string }) {
  const activity = useQuery(
    "seat_activity",
    { seat: handle, days: ACTIVITY_DAYS, previous: true },
    { enabled: handle !== "", pollMs: CODE_LIST_POLL_MS },
  );
  const row = activity.data?.seats?.find((r) => r.handle === handle);
  return (
    <QueryState error={activity.error} refusal={activity.refusal} loading={activity.loading}>
      <StatGroup columns={3}>
        <StatCard
          label="Changes opened"
          value={row ? fmtCount(row.changes_opened) : EMPTY_VALUE}
          sub={`the last ${ACTIVITY_DAYS} days`}
        />
        <StatCard
          label="Reviews given"
          value={row ? fmtCount(row.reviews_given) : EMPTY_VALUE}
          sub={`the last ${ACTIVITY_DAYS} days`}
        />
        <StatCard
          label="Findings received"
          value={row ? fmtCount(row.findings_received) : EMPTY_VALUE}
          sub="raised on the changes it owns"
        />
      </StatGroup>
    </QueryState>
  );
}
