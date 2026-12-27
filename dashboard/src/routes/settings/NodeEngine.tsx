/**
 * What a node's engine is busy with, on its page: the places in its code where its
 * processors, its locks, its goroutines and its memory are.
 *
 * NAMES OF FUNCTIONS SAY LITTLE to whoever doesn't know the code, so this tab alone
 * has a way to Ask Crewlet, who reads the same of the node and says what it means.
 */

import {
  Button,
  Card,
  CodeBlock,
  InlineCode,
  TableTextCell,
  type DataGridColumn,
  type DataGridSummaryRow,
} from "@crewlethq/ui";
import { useState, type ReactNode } from "react";

import { useAssistantControl } from "~/app/assistant/control.ts";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import type {
  NodeProfileAnswer,
  ProfileBusy,
  ProfileHeld,
  ProfileHolding,
  ProfileMemory,
  ProfilePlace,
  ProfileWaiting,
} from "~/contract/nodeLooks.ts";
import { fmtBytes, fmtCores, fmtCount, fmtDuration, plural } from "~/lib/format.ts";
import { numberFormat } from "~/lib/formatters.ts";
import { useNodeLook } from "~/lib/useNodeLook.ts";
import { Bar, coresWords } from "./Machine.tsx";
import { Looked, WatchBar, figure } from "./NodeLook.tsx";

export function NodeEngineTab({ node }: { node: string }) {
  const look = useNodeLook("node_profile", node);
  const assistant = useAssistantControl();
  return (
    <>
      <WatchBar look={look} node={node}>
        {!assistant.unavailable && (
          <Button
            variant="secondary"
            size="small"
            onClick={() =>
              assistant.askAbout(
                `What is the engine of ${node} busy with right now, and is anything wrong with it?`,
                { send: false },
              )
            }
          >
            Ask Crewlet about this
          </Button>
        )}
      </WatchBar>
      <Looked look={look} waiting={`Watching the engine of ${node}`}>
        {(answer) => (
          <>
            <Busy answer={answer} />
            {answer.locks.held.length > 0 && <Locks {...answer.locks} />}
            <Waiting {...answer.goroutines} />
            <Memory memory={answer.memory} />
          </>
        )}
      </Looked>
    </>
  );
}

const THREE_PLACES: Intl.NumberFormatOptions = Object.freeze({
  minimumFractionDigits: 3,
  maximumFractionDigits: 3,
});

/** Every figure of a column to the same place, since they are read against each other. */
const exact = (n: number) => numberFormat(undefined, THREE_PLACES).format(n);

/** A place's functions in full, from the first that was called to the last. */
function stepsOf({ of, path, in: called }: ProfilePlace): string[] {
  const own = path.map((f) => (of && f !== "…" ? `${of}.${f}` : f));
  return called ? [...own, called] : own;
}

/**
 * A list of places, each by the last function there is somebody to ask about: Crewlet's own, else
 * the library's. The way to it opens under the row.
 */
function Places<T extends ProfilePlace>({
  name,
  label,
  header,
  rows,
  columns,
  all,
}: {
  name: string;
  label: string;
  /** What the column of the places is called. */
  header: string;
  rows: T[];
  columns: DataGridColumn<T>[];
  all: DataGridSummaryRow[];
}) {
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  const keyOf = (row: T) => rows.indexOf(row).toString();
  return (
    <DataGrid<T>
      name={name}
      aria-label={label}
      rows={rows}
      rowKey={keyOf}
      columns={[
        {
          key: "at",
          header,
          floor: "14rem",
          overflow: "truncate",
          title: (row) => stepsOf(row).join(" → "),
          cell: (row) => <Place at={row} />,
        },
        ...columns,
      ]}
      expansion={{
        isExpanded: (row) => open.has(keyOf(row)),
        onToggle: (row) =>
          setOpen((was) => {
            const next = new Set(was);
            if (!next.delete(keyOf(row))) next.add(keyOf(row));
            return next;
          }),
        label: (row, isOpen) =>
          `${isOpen ? "Hide" : "Show"} the way to ${row.path.at(-1) ?? row.in ?? "this place"}`,
        render: (row) => <CodeBlock code={stepsOf(row).join("\n")} plain copyable />,
      }}
      summaryRows={all}
    />
  );
}

function Place({ at: { of, path, in: called } }: { at: ProfilePlace }) {
  const last = path.at(-1) ?? called;
  const more = [of && `of ${of}`, called !== last && called && `in ${called}`].filter(Boolean);
  return (
    <>
      <InlineCode>{last}</InlineCode>
      {more.length > 0 && <span className="t-caption"> {more.join(", ")}</span>}
    </>
  );
}

const whole = (key: string, label: string, column: string, figure: ReactNode) => ({
  key,
  label,
  cells: { [column]: figure },
});

const BUSY = [
  figure<ProfileBusy>({ key: "cores", header: "Cores", of: (b) => b.cores, format: exact }),
];
const HELD = [
  figure<ProfileHeld>({
    key: "waited",
    header: "Seconds waited",
    of: (h) => h.waited_seconds,
    format: exact,
  }),
];
const HOLDING = [
  figure<ProfileHolding>({ key: "bytes", header: "Memory", of: (h) => h.bytes, format: fmtBytes }),
];
const WAITING: DataGridColumn<ProfileWaiting>[] = [
  {
    key: "state",
    header: "Waiting for",
    shrink: true,
    sortValue: (w) => w.state,
    cell: (w) => <TableTextCell>{w.state}</TableTextCell>,
  },
  figure({
    key: "longest",
    header: "Longest",
    of: (w) => w.longest_minutes || undefined,
    format: (n) => fmtDuration(n * 60_000),
    emptyLabel: "Under a minute",
  }),
  figure({ key: "count", header: "Goroutines", of: (w) => w.count, format: fmtCount }),
];

function Busy({ answer }: { answer: NodeProfileAnswer }) {
  const { cores, cores_allowed: allowed, busy, waited_to_run: waited } = answer;
  return (
    <Card padding="none">
      <Card.Header subtitle="the places in its code that kept a processor busy">
        <Card.Title>What the engine works on</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        <Bar
          label="CPU"
          of={{ used: cores, of: allowed, words: `${fmtCores(cores)} of ${coresWords(allowed)}` }}
        >
          {waited &&
            `What was ready to run got a processor within ${fmtMs(waited.half_ms)} half of the time, and within ${fmtMs(waited.p99_ms)} 99 times of 100.`}
        </Bar>
      </Card.Body>
      <Places
        name="node-busy"
        label="Where the engine kept a processor busy"
        header="Busy at"
        rows={busy}
        columns={BUSY}
        all={[
          whole("elsewhere", "Other places", "cores", exact(answer.elsewhere_cores)),
          whole("collecting", "Collecting garbage", "cores", exact(answer.collecting_cores)),
        ]}
      />
    </Card>
  );
}

const TWO_DIGITS: Intl.NumberFormatOptions = Object.freeze({ maximumSignificantDigits: 2 });

/** Some thousandths of a second, down to the smallest there are buckets for. */
const fmtMs = (ms: number) =>
  ms < 1 ? `${numberFormat(undefined, TWO_DIGITS).format(ms)}ms` : fmtDuration(ms);

function Locks({ waited_seconds: waited, held }: NodeProfileAnswer["locks"]) {
  return (
    <Card padding="none">
      <Card.Header subtitle="the locks that others waited for, by where each was let go">
        <Card.Title>What held it up</Card.Title>
      </Card.Header>
      <Places
        name="node-locks"
        label="The locks that others waited for"
        header="Let go at"
        rows={held}
        columns={HELD}
        all={[whole("all", "Every lock", "waited", exact(waited))]}
      />
    </Card>
  );
}

function Waiting({ count, waiting }: NodeProfileAnswer["goroutines"]) {
  return (
    <Card padding="none">
      <Card.Header subtitle="its goroutines at the end, by where they wait">
        <Card.Title>What waits</Card.Title>
      </Card.Header>
      <Places
        name="node-waiting"
        label="Where the engine’s goroutines wait"
        header="Waits at"
        rows={waiting}
        columns={WAITING}
        all={[whole("all", "In all, listed or not", "count", fmtCount(count))]}
      />
    </Card>
  );
}

function Memory({ memory }: { memory: ProfileMemory }) {
  const { total_bytes: total, live_bytes: live, limit_bytes: limit } = memory;
  return (
    <Card padding="none">
      <Card.Header subtitle="by where in its code it was made; the store’s own isn’t in it">
        <Card.Title>What holds its memory</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        <p className="t-caption">
          {`The engine holds ${fmtBytes(total)} of the machine’s memory and asked for ${fmtBytes(memory.allocated_bytes_per_second)} a second. It collects garbage once ${fmtBytes(memory.collects_at_bytes)} are in use, which it did ${plural(memory.collections, "time")} meanwhile.`}
          {limit ? ` It may take ${fmtBytes(limit)}.` : ""}
        </p>
      </Card.Body>
      <Places
        name="node-memory"
        label="Where the memory in use was made"
        header="Made at"
        rows={memory.holding}
        columns={HOLDING}
        all={[whole("all", "In use, listed or not", "bytes", fmtBytes(live))]}
      />
    </Card>
  );
}
