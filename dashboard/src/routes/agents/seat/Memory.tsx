/**
 * What a seat remembers. Its Sessions, the section after this on the Activity
 * tab (`Sessions.tsx`), hold what its harness wrote on each turn and how each
 * turn ended, which is also what a conversation's next turn continues and is
 * told.
 *
 * # Read from the node that holds the seat
 *
 * A seat's memory is written to the store of the node running it, and a
 * compacted changelog carries it to whichever node holds the seat next — so
 * the holder's copy is the one kept current, and any other node's may be a
 * placement behind. The memory here is the HOLDER'S (`held_by`), asked across
 * the fleet; a seat no node holds answers `none`, with nothing in it, and the
 * tab says why rather than drawing a seat that remembers nothing.
 *
 * # A header counts the whole, a list shows the newest
 *
 * Every header is the TOTAL the holder counted — never the length of the page
 * it sent, which is fifty at most — and every list cut short says "Latest 50
 * of 142" in its header, the same words on both (`components/memory.tsx`,
 * whose diary and episode cards Doclet › Agent diaries draws too), so the
 * two cannot silently disagree.
 */

import { Skeleton } from "@crewlethq/ui";
import { QueryState } from "~/components/common.tsx";
import { DiaryCard, EpisodesCard, heldWords, MEMORY_ROWS } from "~/components/memory.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import type { Seat } from "~/lib/seats.ts";

export function Memory({ seat, now }: { seat: Seat; now: number }) {
  const handle = seat.handle;
  const memory = useQuery("agent_memory", { id: handle }, { enabled: handle !== "" });
  const data = memory.data;
  return (
    <div className="col gap-4">
      {memory.loading && !data && (
        <Skeleton variant="text" rows={5} label="Loading this seat's memory" />
      )}
      <QueryState error={memory.error} refusal={memory.refusal} loading={memory.loading && !data}>
        {data && (
          <>
            <p className="t-caption">{heldWords(data.held_by)}</p>
            <DiaryCard memory={data} cap={MEMORY_ROWS} />
            <EpisodesCard memory={data} now={now} />
          </>
        )}
      </QueryState>
    </div>
  );
}
