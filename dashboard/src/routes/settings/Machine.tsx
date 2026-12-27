/**
 * What a node's machine is doing, as the node measured it (`internal/machine`):
 * a bar for each thing it can run out of, and a line for each thing that moves.
 *
 * NO BAR IS COLOURED BY ITS FILL. A busy machine is a number, not a state, and
 * this screen sets no threshold: what is wrong on a node is its alarm table's
 * to say. So every bar is the kit's `quantity` tone.
 *
 * NOT MEASURED IS NOT ZERO. The engine leaves out a figure the machine does not
 * give; its line is not drawn, and in the table its cell is a worded dash.
 */

import { type ReactNode } from "react";

import {
  Card,
  DescriptionList,
  EmptyState,
  EmptyValue,
  InlineCode,
  Meter,
  TableDateCell,
  TableNumberCell,
  type DescriptionListEntry,
} from "@crewlethq/ui";

import { fmtBytes, fmtCores, fmtPct, openSentence } from "~/lib/format.ts";
import { numberFormat } from "~/lib/formatters.ts";
import type { MachineMemory, MachinePressure } from "~/contract/fleet.ts";
import type {
  MachineHolding,
  MachineReading,
  MachineSystem,
  MachineVolume,
} from "~/protocol/index.ts";

/** What a node keeps on a volume, in words. */
const HOLDS_WORDS: Record<MachineHolding, string> = {
  store: "database",
  snapshots: "snapshots",
  stream: "event stream",
  git_cache: "git cache",
  boxes: "boxes",
  harnesses: "harnesses",
  backups: "backups",
  temp: "temporary files",
};

/** How much of something the node may use is in use, and that in words. */
export interface InUse {
  used: number;
  of: number;
  words: string;
}

const TWO_PLACES: Intl.NumberFormatOptions = Object.freeze({ maximumFractionDigits: 2 });

/** How many processors: "8 cores", "1.5 cores". */
export const coresWords = (n: number) =>
  `${numberFormat(undefined, TWO_PLACES).format(n)} ${n === 1 ? "core" : "cores"}`;

export function cpuInUse(m: Pick<MachineReading, "cpu"> | undefined): InUse | null {
  const cpu = m?.cpu;
  if (cpu?.used === undefined) return null;
  return {
    used: cpu.used,
    of: cpu.cores,
    words: `${fmtCores(cpu.used)} of ${coresWords(cpu.cores)}`,
  };
}

/**
 * The node's memory, of what it holds and can still have: less than its limit
 * where others have taken part of that, and it runs out there.
 */
export function memoryInUse(m: Pick<MachineReading, "memory"> | undefined): InUse | null {
  const memory = m?.memory;
  if (!memory) return null;
  const { used_bytes: used, available_bytes: left } = memory;
  return { used, of: used + left, words: `${fmtBytes(used)} of ${fmtBytes(used + left)}` };
}

/**
 * A volume's, of what the node can have of it, as `df` counts: what is kept for
 * root is neither used nor free, so a volume the node cannot write to is full.
 */
export function volumeInUse(v: MachineVolume): InUse {
  const of = v.used_bytes + v.free_bytes;
  return { used: v.used_bytes, of, words: `${fmtBytes(v.used_bytes)} of ${fmtBytes(of)}` };
}

/** How full, 0 to 1; null where it is not measured, or of nothing. */
export function shareOf(n: InUse | null): number | null {
  return n && n.of > 0 ? n.used / n.of : null;
}

/** The volume the node will fill first, by its mount. */
export function diskInUse(m: MachineReading | undefined): InUse | null {
  let fullest: InUse | null = null;
  for (const v of m?.volumes ?? []) {
    const next = volumeInUse(v);
    if ((shareOf(next) ?? 0) > (shareOf(fullest) ?? -1)) {
      fullest = { ...next, words: `${v.mount}: ${next.words}` };
    }
  }
  return fullest;
}

/** How full something is, in the Nodes table: a percentage, its figures on hover. */
export function InUseCell({ of }: { of: InUse | null }) {
  return (
    <span title={of?.words}>
      <TableNumberCell
        value={shareOf(of)}
        format={(share) => fmtPct(share, 1)}
        emptyLabel="Not measured"
      />
    </span>
  );
}

/** A share of the time: a tenth of a percent where it is under ten. */
export const timeShare = (n: number) => (n === 0 ? "0%" : fmtPct(n, 1, n < 0.1 ? 1 : 0));

export const rate = (bytesPerSecond: number) => `${fmtBytes(bytesPerSecond)}/s`;

/** The parts that were measured, each with its words, joined; "" where none was. */
function measured(parts: readonly (readonly [number | undefined, (n: number) => string])[]) {
  return parts.flatMap(([n, words]) => (n === undefined ? [] : [words(n)])).join(", ");
}

/** What work stood waiting for, each with its share of the time; "" where none was measured. */
export const waitedFor = (pressure: MachinePressure | undefined) =>
  measured([
    [pressure?.cpu, (n) => `a processor ${timeShare(n)}`],
    [pressure?.memory, (n) => `memory ${timeShare(n)}`],
    [pressure?.io, (n) => `a disk ${timeShare(n)}`],
  ]);

/** What moved, waited and stood on the machine, a line for each it measured. */
function lines({ cpu, memory, network, pressure, system }: MachineReading, now: number) {
  const out: DescriptionListEntry[] = [];
  const say = (term: string, detail: ReactNode) => {
    if (detail) out.push([term, detail]);
  };
  say(
    "Network",
    network && `${rate(network.in_bytes_per_second)} in, ${rate(network.out_bytes_per_second)} out`,
  );
  say(
    "Load average",
    cpu?.load_average && `${cpu.load_average.map(fmtCores).join(", ")} over 1, 5 and 15 minutes`,
  );
  const waited = waitedFor(pressure);
  say("Work waited for", waited && `${waited} of the time`);
  say(
    "CPU time lost",
    measured([
      [cpu?.iowait, (n) => `${timeShare(n)} idle, waiting for a disk`],
      [cpu?.steal, (n) => `${timeShare(n)} taken by its host`],
    ]),
  );
  const { swap_total_bytes: swap, swap_used_bytes: swapped } = memory ?? {};
  say("Swap", swap && swapped !== undefined && `${fmtBytes(swapped)} of ${fmtBytes(swap)}`);
  say("Up since", system?.booted_at && <TableDateCell value={system.booted_at} now={now} />);
  return out;
}

/** A bar for one thing that can run out, and a line under it. */
export function Bar({
  label,
  of,
  whole,
  children,
}: {
  label: ReactNode;
  of: InUse | null;
  /** What there is of it, for a reading that has not measured how much is in use. */
  whole?: string;
  children?: ReactNode;
}) {
  return (
    <div className="col gap-1">
      {of ? (
        <Meter tone="quantity" label={label} value={of.used} max={of.of} valueText={of.words} />
      ) : (
        <div className="row gap-2">
          <span className="t-cell">{label}</span>
          <span className="spacer" />
          <span className="t-caption">{whole}</span>
          <EmptyValue label="What of it is in use is not measured yet" />
        </div>
      )}
      {children && <span className="t-caption">{children}</span>}
    </div>
  );
}

/** What a node keeps on a volume, and what its disk is moving. */
function volumeWords(v: MachineVolume): string {
  const holds = v.holds.map((what) => HOLDS_WORDS[what as MachineHolding] ?? what).join(", ");
  const moves = measured([
    [v.read_bytes_per_second, (n) => `${rate(n)} read`],
    [v.written_bytes_per_second, (n) => `${rate(n)} written`],
  ]);
  return [openSentence(holds), moves].filter(Boolean).join(" · ");
}

const systemWords = (system: MachineSystem | undefined) =>
  [system?.os, system?.kernel, system?.arch].filter(Boolean).join(", ") || undefined;

/** Said under what the node is held to less of than its machine has. */
const LIMITED = "Its own limit. The machine has more.";

function memoryWords(memory: MachineMemory): string | false {
  if (memory.used_bytes + memory.available_bytes < memory.total_bytes) {
    return `Its own limit is ${fmtBytes(memory.total_bytes)}, but others have taken part of that.`;
  }
  return memory.limited && LIMITED;
}

export function MachineCard({ machine, now }: { machine?: MachineReading; now: number }) {
  return (
    <Card padding="none">
      <Card.Header subtitle={systemWords(machine?.system)}>
        <Card.Title>Machine</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        {machine ? (
          <div className="col gap-4">
            <div className="grid grid-auto-lg">
              {machine.cpu && (
                <Bar label="CPU" of={cpuInUse(machine)} whole={coresWords(machine.cpu.cores)}>
                  {machine.cpu.limited && LIMITED}
                </Bar>
              )}
              {machine.memory && (
                <Bar label="Memory" of={memoryInUse(machine)}>
                  {memoryWords(machine.memory)}
                </Bar>
              )}
              {machine.volumes?.map((v) => (
                <Bar
                  key={v.mount}
                  label={
                    <>
                      Disk <InlineCode>{v.mount}</InlineCode>
                    </>
                  }
                  of={volumeInUse(v)}
                >
                  {volumeWords(v)}
                </Bar>
              ))}
            </div>
            <DescriptionList dense items={lines(machine, now)} />
          </div>
        ) : (
          <EmptyState
            size="compact"
            headingLevel="none"
            title="This node isn’t saying what its machine is doing"
            description="A node says it within a minute of starting, and every 15 seconds after."
          />
        )}
      </Card.Body>
    </Card>
  );
}
