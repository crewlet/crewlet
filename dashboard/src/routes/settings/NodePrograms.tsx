/**
 * What runs on a node's machine, on its page: the programs that took most of it
 * while the node watched, each with whose it is.
 *
 * WHAT ISN'T SHOWN STANDS OVER THE LIST, not under it: a reader who looks for what
 * fills the machine has to know that it may be missing before reading the rows.
 */

import {
  Card,
  InlineCode,
  TableDateCell,
  TableEntityCell,
  TableNumberCell,
  TableTextCell,
  peekRowActivation,
} from "@crewlethq/ui";

import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { plainSeat } from "~/app/frame/cells.tsx";
import { peekHref, usePeekControls } from "~/app/frame/peekAddress.ts";
import type {
  NodeProgram,
  NodeProgramsAnswer,
  PROGRAM_OWNERS,
  PROGRAMS_UNSEEN,
} from "~/contract/nodeLooks.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtBytes, fmtCores, fmtCount, plural } from "~/lib/format.ts";
import { useSeatBadgeOf } from "~/lib/seats.ts";
import { useNodeLook } from "~/lib/useNodeLook.ts";
import { Bar, coresWords, cpuInUse, memoryInUse, rate, waitedFor } from "./Machine.tsx";
import { Looked, WatchBar, figure } from "./NodeLook.tsx";

export function NodeProgramsTab({ node }: { node: string }) {
  const look = useNodeLook("node_programs", node);
  return (
    <>
      <WatchBar look={look} node={node} />
      <Looked look={look} waiting={`Watching what runs on ${node}`}>
        {(answer) => <Programs answer={answer} />}
      </Looked>
    </>
  );
}

/** What each thing that a node can't show is, in a sentence. */
const UNSEEN: Readonly<Record<(typeof PROGRAMS_UNSEEN)[number], string>> = {
  other_users:
    "Other users’ programs aren’t shown: this machine hides them from the user that Crewlet runs as.",
  outside_this_container: "This node runs in a container, and what runs outside that isn’t shown.",
  boxes: "What runs in its agents’ containers isn’t shown, or is listed as another user’s.",
};

/** Whose a program is that is no agent's, by what the node calls its owner. */
const OWNERS: Readonly<Record<(typeof PROGRAM_OWNERS)[number], (p: NodeProgram) => string>> = {
  engine: () => "Crewlet",
  box: ({ box, check }) => (check ? `The ${check} check` : `Box ${box ?? ""}`),
  kernel: () => "The kernel",
  other: ({ user }) => (user ? `User ${user}` : "Somebody else"),
};

const whose = (p: NodeProgram) => (OWNERS[p.of as keyof typeof OWNERS] ?? OWNERS.other)(p);

/** A run's turn, which its row opens. Everything else has no page. */
const turnOf = (p: NodeProgram) => (p.agent && p.turn_id ? p.turn_id : undefined);

const NOT_MEASURED = "Not measured";

/** The columns that most machines have nothing to say in, each drawn only where a program does. */
const SELDOM = [
  figure<NodeProgram>({
    key: "swapped",
    header: "Swapped out",
    of: (p) => p.swapped_bytes,
    format: fmtBytes,
    emptyLabel: NOT_MEASURED,
    drop: 3,
  }),
  figure<NodeProgram>({
    key: "read",
    header: "Read",
    of: (p) => p.read_bytes_per_second,
    format: rate,
    emptyLabel: NOT_MEASURED,
    drop: 4,
  }),
  figure<NodeProgram>({
    key: "written",
    header: "Written",
    of: (p) => p.written_bytes_per_second,
    format: rate,
    emptyLabel: NOT_MEASURED,
    drop: 5,
  }),
  figure<NodeProgram>({
    key: "stuck",
    header: "Waiting for a disk",
    of: (p) => p.waiting_for_disk,
    format: fmtCount,
    emptyLabel: NOT_MEASURED,
    drop: 6,
  }),
];

function Programs({ answer }: { answer: NodeProgramsAnswer }) {
  const seatBadge = useSeatBadgeOf();
  const now = useNow();
  const { open: openPeek } = usePeekControls();
  const { programs, rest, cpu, memory, pressure, unseen = [] } = answer;
  const waited = waitedFor(pressure);
  return (
    <Card padding="none">
      <Card.Header subtitle="those that take most of it first">
        <Card.Title>What runs on the machine</Card.Title>
      </Card.Header>
      {(cpu || memory || waited || unseen.length > 0) && (
        <Card.Body padding="md">
          <div className="col gap-3">
            <div className="grid grid-auto-lg">
              {cpu && <Bar label="CPU" of={cpuInUse(answer)} whole={coresWords(cpu.cores)} />}
              {memory && <Bar label="Memory" of={memoryInUse(answer)} />}
            </div>
            {waited && <p className="t-caption">{`Work waited for ${waited} of the time.`}</p>}
            {unseen.map((what) => (
              <p key={what} className="t-caption">
                {UNSEEN[what as keyof typeof UNSEEN] ?? `Not shown: ${what}.`}
              </p>
            ))}
          </div>
        </Card.Body>
      )}
      <DataGrid<NodeProgram>
        name="node-programs"
        aria-label="What runs on the machine"
        rows={programs}
        rowKey={(p) => [p.of, p.box, p.user, p.name].join(" ")}
        rowHref={(p) => {
          const turn = turnOf(p);
          return turn && peekHref({ kind: "run", id: turn });
        }}
        onRowActivate={peekRowActivation<NodeProgram>((p) => {
          const turn = turnOf(p);
          if (turn) openPeek({ kind: "run", id: turn });
        })}
        columns={[
          {
            key: "program",
            header: "Program",
            sortValue: (p) => p.name,
            cell: (p) => <InlineCode>{p.name}</InlineCode>,
          },
          {
            key: "whose",
            header: "Whose",
            sortValue: (p) => p.agent ?? whose(p),
            // NOT `linkedSeat`: a run's row is a link already.
            cell: (p) =>
              p.agent ? (
                <TableEntityCell {...plainSeat({ ...seatBadge(p.agent) })} />
              ) : (
                <TableTextCell>{whose(p)}</TableTextCell>
              ),
          },
          figure({
            key: "processes",
            header: "Processes",
            of: (p) => p.count,
            format: fmtCount,
            drop: 2,
          }),
          figure({
            key: "cores",
            header: "Cores",
            of: (p) => p.cores,
            format: fmtCores,
            emptyLabel: NOT_MEASURED,
          }),
          figure({
            key: "memory",
            header: "Memory",
            of: (p) => p.memory_bytes,
            format: fmtBytes,
            emptyLabel: NOT_MEASURED,
          }),
          ...SELDOM.filter(({ sortValue }) =>
            programs.some((p) => Number(sortValue?.(p) ?? 0) > 0),
          ),
          {
            key: "since",
            header: "Started",
            align: "right",
            shrink: true,
            drop: 1,
            sortValue: (p) => Date.parse(p.since),
            cell: (p) => <TableDateCell value={p.since} now={now} />,
          },
        ]}
        summaryRows={
          rest && [
            {
              key: "rest",
              label: plural(rest.programs, "more program"),
              cells: {
                processes: <TableNumberCell value={rest.count} format={fmtCount} />,
                cores: (
                  <TableNumberCell value={rest.cores} format={fmtCores} emptyLabel={NOT_MEASURED} />
                ),
                memory: (
                  <TableNumberCell
                    value={rest.memory_bytes}
                    format={fmtBytes}
                    emptyLabel={NOT_MEASURED}
                  />
                ),
              },
            },
          ]
        }
      />
    </Card>
  );
}
