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
import { startsNow } from "~/lib/nodeAway.ts";
import { removalOf } from "~/lib/nodeRemoval.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { FleetAnswer, MachineHistoriesAnswer } from "~/protocol/index.ts";
import { HISTORY_POLL_MS, HistoryCard, useMachineHistory } from "./MachineHistory.tsx";
import { AwayTag } from "./AwayTag.tsx";
import { NodeAlarms } from "./NodeAlarms.tsx";
import { RemovalTag } from "./NodeRemoval.tsx";
import { NodeTabs } from "./NodeTabs.tsx";

type Kept = MachineHistoriesAnswer["nodes"][number];

/**
 * The nodes that are gone, where any is: every one with a history but those in `known`,
 * the live ones and those the fleet's records say are away or removed.
 */
export function GoneNodes({ known, now }: { known: readonly { id: string }[]; now: number }) {
  const { data, error, refusal } = useQuery("machine_histories", undefined, {
    pollMs: HISTORY_POLL_MS,
  });
  const gone = useMemo(
    () => (data?.nodes ?? []).filter((n) => !known.some((k) => k.id === n.node)),
    [data, known],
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
 * What became of a node that holds no lease, by what the fleet's answer says of it: that it was
 * removed or is away, or an alarm that it should run. Null where that knows no such node.
 */
export function downTag(id: string, answer: FleetAnswer): React.ReactElement | null {
  const removal = removalOf(answer, id);
  if (removal) return <RemovalTag removal={removal} />;
  const away = answer.away.find((a) => a.node === id);
  if (away) return <AwayTag away={away} />;
  const missed = answer.alarms?.some((a) => a.about === "node" && a.name === id);
  return missed ? GONE : null;
}

const GONE = <Tag variant="neutral">gone</Tag>;

/**
 * One node that holds no lease: what the fleet says became of it, its alarm where it should run,
 * and what is kept of its machine; `none` where nothing knows it. ITS HISTORY IS OPENED ON ITS LAST
 * HOUR, since why it went is what is asked of it, and is asked for by its own name: the list has a
 * bound, and an address may be older.
 */
export function GoneNode({
  id,
  answer,
  notes,
  actions,
  now,
  none,
}: {
  id: string;
  answer: FleetAnswer;
  /** What the fleet's records say of it. */
  notes: React.ReactNode;
  /** What there is to do with it. */
  actions: React.ReactNode;
  now: number;
  none: React.ReactNode;
}) {
  const history = useMachineHistory(id, "hour");
  const { data, loading, error, refusal } = history;
  const alarms = <NodeAlarms answer={answer} node={id} />;
  const machine = data && <HistoryCard {...history} />;
  const away = answer.away.find((a) => a.node === id);
  const tag = downTag(id, answer);
  if (!data && !tag) {
    if (loading) return <Skeleton variant="text" rows={6} label="Loading" />;
    return (
      <>
        {alarms}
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
        status={tag ?? GONE}
        actions={actions}
        facts={
          data
            ? [
                {
                  label: "Last heard of",
                  value: <TableDateCell value={data.kept.until} now={now} />,
                },
                {
                  label: "History from",
                  value: <TableDateCell value={data.kept.from} now={now} />,
                },
              ]
            : undefined
        }
      />
      {notes}
      {alarms}
      {away && startsNow(away) ? (
        <NodeTabs node={id} running={false}>
          {machine}
        </NodeTabs>
      ) : (
        machine
      )}
    </>
  );
}
