/**
 * A listing of meets, as Live › Meets draws every seat's and an agent's page its own:
 * apart from the meet's page, whose parts an agent's page would load for nothing.
 */

import { useCallback, useMemo } from "react";
import {
  Tag,
  TableDateCell,
  TableEntityCell,
  type DataGridActivationEvent,
  peekClickHandler,
} from "@crewlethq/ui";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { plainSeat } from "~/app/frame/cells.tsx";
import { peekHref, usePeekControls } from "~/app/frame/peekAddress.ts";
import { fmtCount, tsKey } from "~/lib/format.ts";
import { indexOrg, useSeatBadgeOf } from "~/lib/seats.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import type { MeetRow } from "~/protocol/index.ts";

/** A handle resolved to its seat's name, or the handle itself. */
export function useSeatName(): (handle: string) => string {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  return useCallback((handle: string) => index.byHandle.get(handle)?.name || handle, [index]);
}

/** What a meet is called: its summary, or who called it where it gave none. */
export function meetTitle(meet: MeetRow, seatName: (handle: string) => string): string {
  return meet.summary.trim() || `${seatName(meet.caller.seat)}’s meet`;
}

/** Whether a meet is open, as a tag. */
export function MeetState({ meet }: { meet: MeetRow }) {
  return meet.status === "open" ? (
    <Tag variant="info" dot>
      open
    </Tag>
  ) : (
    <Tag variant="neutral" dot>
      closed
    </Tag>
  );
}

/** Who is in it out of who was called, the count a row and a header share. */
export function joinedOf(meet: MeetRow): string {
  const joined = meet.participants.filter((p) => p.state === "joined").length;
  return `${joined} of ${meet.participants.length} joined`;
}

/** The meets of a listing, the most recently active first. A row opens its meet beside it. */
export function MeetsGrid({
  rows,
  now,
  name,
  loading = false,
  empty,
}: {
  rows: MeetRow[];
  now: number;
  /** What its sort is kept under in the address, where the page has other grids. */
  name?: string;
  loading?: boolean;
  empty?: { title: string; hint: string };
}) {
  const seatBadge = useSeatBadgeOf();
  const seatName = useSeatName();
  const { open: openPeek } = usePeekControls();
  const openMeet = useCallback(
    (m: MeetRow, e: DataGridActivationEvent) => {
      const go = () => openPeek({ kind: "meet", id: m.id });
      if (!("button" in e)) {
        go();
        return;
      }
      peekClickHandler(go)?.(e);
    },
    [openPeek],
  );
  return (
    <DataGrid<MeetRow>
      {...(name ? { name } : {})}
      {...(empty ? { empty } : {})}
      loading={loading}
      rows={rows}
      rowKey={(m) => m.id}
      onRowActivate={openMeet}
      rowHref={(m) => peekHref({ kind: "meet", id: m.id })}
      defaultSort="-last"
      columns={[
        {
          key: "state",
          header: "State",
          shrink: true,
          sortValue: (m) => m.status,
          cell: (m) => <MeetState meet={m} />,
        },
        {
          key: "about",
          header: "About",
          floor: "12rem",
          phoneLead: true,
          sortValue: (m) => meetTitle(m, seatName),
          cell: (m) => <span className="truncate">{meetTitle(m, seatName)}</span>,
        },
        {
          key: "caller",
          header: "Called by",
          floor: "8rem",
          sortValue: (m) => seatName(m.caller.seat),
          cell: (m) => <TableEntityCell {...plainSeat({ ...seatBadge(m.caller.seat) })} />,
        },
        {
          key: "seats",
          header: "Seats",
          shrink: true,
          drop: 2,
          sortValue: (m) => m.participants.length,
          cell: (m) => joinedOf(m),
        },
        {
          key: "messages",
          header: "Messages",
          align: "right",
          shrink: true,
          drop: 1,
          sortValue: (m) => m.used,
          cell: (m) => `${fmtCount(m.used)} of ${fmtCount(m.budget)}`,
        },
        {
          key: "last",
          header: "Last message",
          align: "right",
          shrink: true,
          sortValue: (m) => tsKey(m.last_at),
          cell: (m) => <TableDateCell value={m.last_at} now={now} />,
        },
      ]}
    />
  );
}
