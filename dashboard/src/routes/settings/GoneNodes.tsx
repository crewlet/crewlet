/**
 * The nodes that hold no lease and whose machine still has a history
 * (`machine_histories`): the list under the Nodes table, and the page each opens.
 *
 * A NODE THAT STOPPED RENEWING IS IN NO LEASE ROW, so what it was doing before is
 * the one thing left to read of it, for the 30 days it is kept.
 */

import { useMemo } from "react";

import { Card, InlineCode, Skeleton, TableDateCell, Tag } from "@crewlethq/ui";

import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { ObjectHeader } from "~/app/frame/ObjectHeader.tsx";
import { peekHref } from "~/app/frame/peekAddress.ts";
import { QueryState } from "~/components/common.tsx";
import { fmtCount } from "~/lib/format.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { MachineHistoriesAnswer } from "~/protocol/index.ts";
import { HISTORY_POLL_MS, HistoryCard, useMachineHistory } from "./MachineHistory.tsx";

type Kept = MachineHistoriesAnswer["nodes"][number];

/** The nodes that are gone, where any is: every one with a history but those in `live`. */
export function GoneNodes({ live, now }: { live: readonly { id: string }[]; now: number }) {
  const { data, error, refusal } = useQuery("machine_histories", undefined, {
    pollMs: HISTORY_POLL_MS,
  });
  const gone = useMemo(
    () => (data?.nodes ?? []).filter((n) => !live.some((l) => l.id === n.node)),
    [data, live],
  );
  if (error && !data) return <QueryState error={error} refusal={refusal} loading={false} />;
  if (gone.length === 0) return null;
  /** Those the answer had no room for, every one of them gone: it lists the last heard of. */
  const unlisted = data ? data.total - data.nodes.length : 0;
  return (
    <Card padding="none">
      <Card.Header
        count={fmtCount(gone.length + unlisted)}
        subtitle="what each was doing is kept for 30 days"
      >
        <Card.Title>Gone</Card.Title>
      </Card.Header>
      <DataGrid<Kept>
        name="gone-nodes"
        rows={gone}
        rowKey={(n) => n.node}
        defaultSort="-seen"
        rowHref={(n) => peekHref({ kind: "node", id: n.node })}
        columns={[
          {
            key: "id",
            header: "Node",
            sortValue: (n) => n.node,
            cell: (n) => <InlineCode>{n.node}</InlineCode>,
          },
          {
            key: "seen",
            header: "Last heard of",
            align: "right",
            shrink: true,
            sortValue: (n) => Date.parse(n.until),
            cell: (n) => <TableDateCell value={n.until} now={now} />,
          },
        ]}
      />
      {unlisted > 0 && (
        <Card.Footer variant="meta">
          These are the {fmtCount(gone.length)} last heard of. The others open by their address.
        </Card.Footer>
      )}
    </Card>
  );
}

/**
 * One node that holds no lease: what is kept of its machine, or `none` where nothing
 * is. IT IS OPENED ON ITS LAST HOUR, since why it went is what is asked of it, and is
 * asked for by its own name: the list has a bound, and an address may be older.
 */
export function GoneNode({ id, now, none }: { id: string; now: number; none: React.ReactNode }) {
  const history = useMachineHistory(id, "hour");
  const { data, loading, error, refusal } = history;
  if (!data) {
    if (loading) return <Skeleton variant="text" rows={6} label="Loading" />;
    return (
      <>
        {none}
        {error !== "not_found" && <QueryState error={error} refusal={refusal} loading={false} />}
      </>
    );
  }
  return (
    <>
      <ObjectHeader
        kind="Node"
        icon="server"
        title={id}
        status={<Tag variant="neutral">gone</Tag>}
        facts={[
          { label: "Last heard of", value: <TableDateCell value={data.kept.until} now={now} /> },
          { label: "History from", value: <TableDateCell value={data.kept.from} now={now} /> },
        ]}
      />
      <HistoryCard {...history} />
    </>
  );
}
