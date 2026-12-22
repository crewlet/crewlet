/**
 * What is using a node's machine: the engine, each box it runs with whose it
 * is, and everything else there.
 *
 * EVERYTHING ELSE IS WHAT IS LEFT of what the machine says is in use, so it is a
 * figure only where the machine's is everybody's and each part of it was
 * measured. A node held to a limit reads its own use alone, and what a box not
 * measured uses would be counted as a stranger's.
 */

import {
  Card,
  TableEntityCell,
  TableNumberCell,
  TableTextCell,
  peekRowActivation,
} from "@crewlethq/ui";

import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { plainSeat } from "~/app/frame/cells.tsx";
import { peekHref, usePeekControls } from "~/app/frame/peekAddress.ts";
import { fmtBytes, plural } from "~/lib/format.ts";
import { useSeatBadgeOf } from "~/lib/seats.ts";
import type { MachineReading } from "~/protocol/index.ts";
import { cores } from "./Machine.tsx";

/** What something uses, each figure undefined where it was not measured. */
interface Share {
  cores?: number | undefined;
  memory_bytes?: number | undefined;
}

type Figure = keyof Share;

/** One user of the machine. */
export interface MachineUser extends Share {
  key: string;
  /** What it is, and for a run its seat's handle and its turn, which its executor is found by. */
  words: string;
  agent?: string | undefined;
  turn?: string | undefined;
}

/** The sum of one figure, undefined where any part of it was not measured. */
function sum(parts: readonly (Share | undefined)[], figure: Figure): number | undefined {
  let all = 0;
  for (const part of parts) {
    const n = part?.[figure];
    if (n === undefined) return undefined;
    all += n;
  }
  return all;
}

/** What `whole` has beyond `parts`, never less than nothing: they are read a moment apart. */
const beyond = (whole: number | undefined, parts: number | undefined) =>
  whole === undefined || parts === undefined ? undefined : Math.max(0, whole - parts);

/** Everything using the machine, one entry each; none where the node does not say. */
export function machineUsers({ cpu, memory, crewlet }: MachineReading): MachineUser[] {
  if (!crewlet) return [];
  const { engine, runs, checks, boxes = [] } = crewlet;
  const users: MachineUser[] = [{ key: "engine", words: "The engine", ...engine }];
  if (!runs || !checks) users.push({ key: "boxes", words: "Its boxes" });
  for (const { box, agent, turn_id: turn, check, cores, memory_bytes } of boxes) {
    const words = check ? `The ${check} check` : "A run";
    users.push({ key: box, words, agent, turn, cores, memory_bytes });
  }
  const unlisted = (runs?.count ?? 0) + (checks?.count ?? 0) - boxes.length;
  if (unlisted > 0) {
    users.push({
      key: "unlisted",
      words: plural(unlisted, "more box", "more boxes"),
      cores: beyond(sum([runs, checks], "cores"), sum(boxes, "cores")),
      memory_bytes: beyond(sum([runs, checks], "memory_bytes"), sum(boxes, "memory_bytes")),
    });
  }
  const everybodys = {
    cores: cpu?.limited ? undefined : cpu?.used,
    memory_bytes: memory?.limited ? undefined : memory?.used_bytes,
  };
  if (everybodys.cores !== undefined || everybodys.memory_bytes !== undefined) {
    users.push({
      key: "else",
      words: "Everything else",
      cores: beyond(everybodys.cores, sum(users, "cores")),
      memory_bytes: beyond(everybodys.memory_bytes, sum(users, "memory_bytes")),
    });
  }
  return users;
}

export function MachineUseCard({ machine }: { machine: MachineReading | undefined }) {
  const seatBadge = useSeatBadgeOf();
  const { open: openPeek } = usePeekControls();
  const users = machine ? machineUsers(machine) : [];
  if (users.length === 0) return null;
  return (
    <Card padding="none">
      <Card.Header subtitle="the engine, its boxes and everything else">
        <Card.Title>What is using the machine</Card.Title>
      </Card.Header>
      <DataGrid<MachineUser>
        name="node-uses"
        rows={users}
        rowKey={(u) => u.key}
        defaultSort="-memory"
        rowHref={(u) => (u.turn ? peekHref({ kind: "run", id: u.turn }) : undefined)}
        onRowActivate={peekRowActivation<MachineUser>((u) => {
          if (u.turn) openPeek({ kind: "run", id: u.turn });
        })}
        columns={[
          {
            key: "who",
            header: "Used by",
            sortValue: (u) => u.agent ?? u.words,
            // NOT `linkedSeat`: a run's row is a link already.
            cell: (u) =>
              u.agent ? (
                <TableEntityCell {...plainSeat({ ...seatBadge(u.agent) })} />
              ) : (
                <TableTextCell>{u.words}</TableTextCell>
              ),
          },
          {
            key: "cores",
            header: "Cores",
            align: "right",
            shrink: true,
            sortValue: (u) => u.cores ?? null,
            cell: (u) => (
              <TableNumberCell value={u.cores} format={cores} emptyLabel="Not measured" />
            ),
          },
          {
            key: "memory",
            header: "Memory",
            align: "right",
            shrink: true,
            sortValue: (u) => u.memory_bytes ?? null,
            cell: (u) => (
              <TableNumberCell value={u.memory_bytes} format={fmtBytes} emptyLabel="Not measured" />
            ),
          },
        ]}
      />
    </Card>
  );
}
