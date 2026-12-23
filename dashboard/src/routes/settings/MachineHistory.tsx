/**
 * What a node's machine did over the last hour, day, week or month
 * (`machine_history`): how much was in use of each thing it can run out of,
 * with Crewlet's own part, then what moved on it and what work waited for.
 *
 * ITS WINDOW ENDS WHERE ITS HISTORY DOES, so the last hour of a node that is
 * gone is the hour before it went, never the empty one before now.
 *
 * A TIME NOBODY MEASURED IS A GAP. The kit joins a line's points across what is
 * missing, which draws a node that was down as one that ran on, so each unbroken
 * stretch is a series of its own in its line's colour, and the legend is drawn
 * here, naming each line once.
 *
 * IN USE IS A SHARE of what the machine had then, so a chart's peak says how near
 * the end it came. The highest reading is drawn beside the average: a step can be
 * hours long, and what a machine died of may have lasted a minute of them.
 */

import { memo, useState, type ReactNode } from "react";

import {
  Card,
  DATA_COLOR_OTHER,
  EmptyState,
  InlineCode,
  Legend,
  SegmentedControl,
  Skeleton,
  TimeSeries,
  dataColor,
} from "@crewlethq/ui";

import { QueryState } from "~/components/common.tsx";
import { useClock } from "~/lib/clock.ts";
import { fmtAt, fmtBytes, fmtCores, fmtCount, fmtSetting } from "~/lib/format.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { MACHINE_WINDOWS } from "~/contract/fleet.ts";
import type {
  MachineColumn,
  MachineHistoryAnswer,
  MachineLine,
  MachineWindow,
} from "~/protocol/index.ts";
import { coresWords, rate, timeShare } from "./Machine.tsx";

const WINDOW_WORDS: Record<MachineWindow, string> = {
  hour: "Hour",
  day: "Day",
  week: "Week",
  month: "Month",
};

/** The engine adds a minute to a history once a minute. */
export const HISTORY_POLL_MS = 60_000;

/** One line of a chart: a value for each step, null where it was not measured. */
interface Line {
  id: string;
  name: string;
  color: string;
  values: MachineColumn;
}

/** One chart: `of` is what its title is of, and `said` the most of it in its own unit. */
export interface MachineChart {
  id: string;
  title: string;
  of?: string;
  said?: string;
  lines: Line[];
  format: (value: number) => string;
}

/** Each entry of `a` with `b`'s beside it, null where either was not measured. */
const both = (
  a: MachineColumn | undefined,
  b: MachineColumn | undefined,
  of: (a: number, b: number) => number | null,
): MachineColumn =>
  (a ?? []).map((one, i) => {
    const other = b?.[i];
    return one == null || other == null ? null : of(one, other);
  });

/** `used` as a percentage of what there was. */
const shareOf = (used: MachineColumn | undefined, room: MachineColumn | undefined) =>
  both(used, room, (n, of) => (of > 0 ? (n / of) * 100 : null));

/** The highest of `used` and what there was then, in words. */
function mostOf(
  used: MachineLine | undefined,
  room: MachineColumn | undefined,
  words: (used: number, room: number) => string,
): string | undefined {
  let at = -1;
  used?.highest.forEach((n, i) => {
    if (n != null && room?.[i] != null && n > (used.highest[at] ?? -1)) at = i;
  });
  return at < 0 ? undefined : `Up to ${words(used!.highest[at]!, room![at]!)}`;
}

const percent = (n: number) => timeShare(n / 100);
/** A size a history gives, which is in MiB. */
const size = (mib: number) => fmtBytes(mib * 1024 ** 2);
const sizeOf = (used: number, room: number) => `${size(used)} of ${size(room)}`;

/** The charts of a history, without the lines and the charts nothing was measured for. */
export function machineCharts(h: MachineHistoryAnswer): MachineChart[] {
  const { cpu, memory, network, pressure, crewlet, volumes = [] } = h;
  const { engine, runs, checks } = crewlet ?? {};
  /** The machine's own use, and the parts of it that are Crewlet's. */
  const inUse = (
    used: MachineLine | undefined,
    room: MachineColumn | undefined,
    part: "cores" | "memory_mib",
  ) => [
    {
      id: "highest",
      name: "Highest",
      color: DATA_COLOR_OTHER,
      values: shareOf(used?.highest, room),
    },
    { id: "average", name: "Average", color: dataColor(0), values: shareOf(used?.average, room) },
    {
      id: "boxes",
      name: "Runs and checks",
      color: dataColor(1),
      values: shareOf(
        both(runs?.[part]?.average, checks?.[part]?.average, (a, b) => a + b),
        room,
      ),
    },
    {
      id: "engine",
      name: "Engine",
      color: dataColor(2),
      values: shareOf(engine?.[part]?.average, room),
    },
  ];
  const moved = (
    first: readonly [string, MachineLine | undefined],
    second: readonly [string, MachineLine | undefined],
  ) =>
    [first, second].map(([name, line], i) => ({
      id: name,
      name,
      color: dataColor(i),
      values: line?.average ?? [],
    }));
  const charts: MachineChart[] = [
    {
      id: "cpu",
      title: "CPU",
      said: mostOf(
        cpu?.used,
        cpu?.cores,
        (used, cores) => `${fmtCores(used)} of ${coresWords(cores)}`,
      ),
      lines: inUse(cpu?.used, cpu?.cores, "cores"),
      format: percent,
    },
    {
      id: "memory",
      title: "Memory",
      said: mostOf(memory?.used_mib, memory?.room_mib, sizeOf),
      lines: inUse(memory?.used_mib, memory?.room_mib, "memory_mib"),
      format: percent,
    },
    {
      id: "boxes",
      title: "Boxes open",
      lines: [
        { id: "runs", name: "Runs", color: dataColor(1), values: runs?.count?.highest ?? [] },
        { id: "checks", name: "Checks", color: dataColor(3), values: checks?.count?.highest ?? [] },
      ],
      format: fmtCount,
    },
    {
      id: "waited",
      title: "Time work waited",
      lines: (
        [
          ["For a processor", pressure?.cpu],
          ["For memory", pressure?.memory],
          ["For a disk", pressure?.io],
        ] as const
      ).map(([name, line], i) => ({
        id: name,
        name,
        color: dataColor(i),
        values: (line?.average ?? []).map((n) => (n === null ? null : n * 100)),
      })),
      format: percent,
    },
    {
      id: "network",
      title: "Network",
      lines: moved(["In", network?.in_bytes_per_second], ["Out", network?.out_bytes_per_second]),
      format: rate,
    },
    ...volumes.flatMap((v): MachineChart[] => [
      {
        id: `disk ${v.mount}`,
        title: "Disk",
        of: v.mount,
        said: mostOf(v.used_mib, v.room_mib, sizeOf),
        lines: [
          {
            id: "highest",
            name: "In use",
            color: dataColor(0),
            values: shareOf(v.used_mib?.highest, v.room_mib),
          },
        ],
        format: percent,
      },
      {
        id: `traffic ${v.mount}`,
        title: "Disk traffic",
        of: v.mount,
        lines: moved(["Read", v.read_bytes_per_second], ["Written", v.written_bytes_per_second]),
        format: rate,
      },
    ]),
  ];
  return charts
    .map((c) => ({ ...c, lines: c.lines.filter((l) => l.values.some((n) => n !== null)) }))
    .filter((c) => c.lines.length > 0);
}

/**
 * A line as the kit draws it: a series for each stretch with no step missing
 * between two points, and none across a step nobody measured.
 */
export function stretches(line: Line, at: readonly number[], step: number) {
  const out: { id: string; name: string; color: string; points: { t: number; v: number }[] }[] = [];
  let last: number | undefined;
  line.values.forEach((v, i) => {
    const t = at[i]!;
    if (v === null) return;
    if (last === undefined || t - last > step) {
      out.push({ id: `${line.id} ${t}`, name: line.name, color: line.color, points: [] });
    }
    out.at(-1)!.points.push({ t, v });
    last = t;
  });
  return out;
}

function Plot({
  chart,
  history,
  at,
  now,
}: {
  chart: MachineChart;
  history: MachineHistoryAnswer;
  at: readonly number[];
  now: number;
}) {
  const { title, of, said, lines, format } = chart;
  return (
    <div className="col gap-1" data-chart={chart.id}>
      <div className="row gap-2 wrap">
        <span className="t-cell">
          {title}
          {of && (
            <>
              {" "}
              <InlineCode>{of}</InlineCode>
            </>
          )}
        </span>
        {said && (
          <span className="t-caption" style={{ marginInlineStart: "auto" }} data-said>
            {said}
          </span>
        )}
      </div>
      <TimeSeries
        label={of ? `${title} ${of}` : title}
        from={Date.parse(history.from)}
        to={Date.parse(history.until)}
        height="7rem"
        format={format}
        formatTime={(t) => fmtAt(new Date(t).toISOString(), now)}
        legend="none"
        series={lines.flatMap((line) => stretches(line, at, history.step_seconds * 1000))}
      />
      {lines.length > 1 && (
        <Legend
          items={lines.map(({ id, name, color }) => ({ id, label: name, color, shape: "line" }))}
        />
      )}
    </div>
  );
}

/** Drawn again only when a history arrives or the reader's day turns, never by the clock. */
const Plots = memo(function Plots({
  history,
  now,
}: {
  history: MachineHistoryAnswer;
  now: number;
}) {
  const at = history.at.map((t) => Date.parse(t));
  return (
    <div className="grid grid-auto-lg">
      {machineCharts(history).map((chart) => (
        <Plot key={chart.id} chart={chart} history={history} at={at} now={now} />
      ))}
    </div>
  );
});

/** The reader's day turns on a quarter of an hour, in every zone there is. */
const QUARTER_MS = 900_000;

/** What the charts cover, in words. */
function covered({ from, until, step_seconds: step }: MachineHistoryAnswer, now: number): string {
  return `${fmtAt(from, now)} to ${fmtAt(until, now)}, in steps of ${fmtSetting(step)}`;
}

/** A node's history over the window its reader picks, `first` until they do. */
export function useMachineHistory(node: string, first: MachineWindow) {
  const [window, onWindow] = useState(first);
  const answer = useQuery("machine_history", { node, window }, { pollMs: HISTORY_POLL_MS });
  return { ...answer, window, onWindow };
}

/** A live node's history, on its page, opened on its last day. */
export function MachineHistoryCard({ node }: { node: string }): ReactNode {
  return <HistoryCard {...useMachineHistory(node, "day")} />;
}

/** One node's history, as [useMachineHistory] has it. */
export function HistoryCard({
  data,
  loading,
  error,
  refusal,
  window,
  onWindow,
}: ReturnType<typeof useMachineHistory>): ReactNode {
  const now = useClock((at) => at - (at % QUARTER_MS));
  const none = error === "not_found";
  return (
    <Card padding="none">
      <Card.Header
        subtitle={data ? covered(data, now) : undefined}
        actions={
          none ? undefined : (
            <SegmentedControl<MachineWindow>
              label="Window"
              semantics="radio"
              size="sm"
              value={window}
              options={MACHINE_WINDOWS.map((w) => ({ value: w, label: WINDOW_WORDS[w] }))}
              onValueChange={onWindow}
            />
          )
        }
      >
        <Card.Title>History</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        {none ? (
          <EmptyState
            size="compact"
            headingLevel="none"
            title="Nothing is kept of this machine yet"
            description="Its history starts a minute or two after the node does, and is kept for 30 days."
          />
        ) : (
          <QueryState error={error} refusal={refusal} loading={false} held={data !== null}>
            {loading && !data && <Skeleton variant="text" rows={8} label="Loading" />}
            {data && <Plots history={data} now={now} />}
          </QueryState>
        )}
      </Card.Body>
    </Card>
  );
}
