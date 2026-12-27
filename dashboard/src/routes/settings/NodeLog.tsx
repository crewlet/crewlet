/**
 * What one node logged, on its page: the lines, the newest first, or each name
 * with how often it was logged.
 *
 * THE NODE ANSWERS FROM ITS OWN COPY, which goes back as far as its size lasts:
 * a window may begin before it does, and the list says so where it ends.
 */

import {
  Button,
  Card,
  CodeBlock,
  DescriptionList,
  InlineCode,
  Input,
  SegmentedControl,
  TableNumberCell,
  TableTextCell,
  Tag,
  TimeRangePicker,
  type DataGridColumn,
  type DataGridRowTone,
  type DescriptionListEntry,
  type TagVariant,
} from "@crewlethq/ui";
import { SearchGlyph } from "@crewlethq/icons/glyphs";
import { useEffect, useMemo, useRef, useState } from "react";

import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { dayBands } from "~/app/frame/dayBands.ts";
import { PageToolbar } from "~/app/frame/PageToolbar.tsx";
import { useDraft, useNavigator, useParam } from "~/app/router.tsx";
import { PageFailed } from "~/components/common.tsx";
import {
  NODE_LOG_LEVELS,
  type NodeLogAnswer,
  type NodeLogLine,
  type NodeLogName,
} from "~/contract/nodeLooks.ts";
import { useClock } from "~/lib/clock.ts";
import { fmtCount, fmtDateTime, fmtDateTimeFull, fmtTime, plural } from "~/lib/format.ts";
import { isRange, spanOf, windowParam, type Offer } from "~/lib/range.ts";
import { rangePickerProps } from "~/lib/rangePicker.ts";
import { nodeLooks, useNodeLook } from "~/lib/useNodeLook.ts";
import { usePaged } from "~/lib/usePaged.ts";
import { useQuiet } from "~/lib/useQuiet.ts";
import { useTimeRange } from "~/lib/useTimeRange.ts";
import { LookAgain, Looked } from "./NodeLook.tsx";

/** AN HOUR, unless the reader asks for more: what the engine answers where no window is named. */
const OFFER: Offer = {
  screen: "node-log",
  ranges: ["15m", "1h", "6h", "1d", "7d"],
  custom: true,
  fallback: "1h",
};

type Level = (typeof NODE_LOG_LEVELS)[number];

/** Each level: what the choice that begins with it is called, and how its lines are marked. */
const LEVELS: Readonly<Record<Level, { from: string; tag: TagVariant; tone?: DataGridRowTone }>> = {
  info: { from: "Everything", tag: "neutral" },
  warn: { from: "Warnings", tag: "warning", tone: "warning" },
  error: { from: "Errors", tag: "danger", tone: "danger" },
};

const levelOf = (level: string) => LEVELS[level as Level] ?? LEVELS.info;

const LevelTag = ({ level }: { level: string }) => <Tag variant={levelOf(level).tag}>{level}</Tag>;

/** The arrangements: each line, or each name once. */
type Shown = "lines" | "names";

export function NodeLogTab({ node }: { node: string }) {
  const nav = useNavigator();
  const [rawLevel, setLevel] = useParam("level", "info");
  const level: Level = (NODE_LOG_LEVELS as readonly string[]).includes(rawLevel)
    ? (rawLevel as Level)
    : "info";
  const [rawShown, setShown] = useParam("by", "lines");
  const shown: Shown = rawShown === "names" ? "names" : "lines";
  const [words] = useParam("q", "");

  // A MINUTE'S CLOCK, which only the picker reads: a named window begins where the clock is as
  // the node is asked, and is no other question a second later.
  const range = useTimeRange(
    useClock((now) => now - (now % 60_000)),
    OFFER,
    false,
  );
  const { window } = range;
  const asked = {
    level,
    q: words,
    ...(isRange(window) ? {} : { since: range.since, until: range.until }),
  };
  const look = useNodeLook("node_log", node, asked, isRange(window) ? spanOf(window) : undefined);
  const since = look.data?.since ?? "";
  const lines = usePaged<NodeLogAnswer, NodeLogLine>(
    {
      data: look.data,
      loading: look.loading,
      error: look.code,
      refusal: look.refusal,
      refetch: () => void look.reload({ quiet: true }),
    },
    { node, ...asked, window: windowParam(window) },
    (cursor, _edges, signal) =>
      nodeLooks.query("node_log", node, { ...asked, since, until: cursor }, signal),
    (answer) => answer.lines,
    (line) => JSON.stringify(line),
    (answer) => answer.next ?? "",
  );
  const narrowed = level !== "info" || words !== "";

  return (
    <>
      <PageToolbar>
        <Search words={words} onSettled={(q) => nav.filter({ q: q || null })} />
        <SegmentedControl<Level>
          label="Lines from"
          semantics="radio"
          size="sm"
          value={level}
          options={NODE_LOG_LEVELS.map((value) => ({ value, label: LEVELS[value].from }))}
          onValueChange={setLevel}
        />
        <SegmentedControl<Shown>
          label="Shown as"
          semantics="radio"
          size="sm"
          value={shown}
          options={[
            { value: "lines", label: "Each line" },
            { value: "names", label: "By name" },
          ]}
          onValueChange={setShown}
        />
        <span className="spacer" />
        <TimeRangePicker size="sm" {...rangePickerProps(range, "Window")} />
        <LookAgain look={look} />
      </PageToolbar>
      <Looked look={look} waiting={`Reading what ${node} logged`}>
        {(answer) => (
          <Card padding="none">
            <Card.Header
              subtitle={`from ${fmtDateTime(answer.since)} until ${fmtDateTime(answer.until)}`}
            >
              <Card.Title>{plural(answer.total, "line")}</Card.Title>
            </Card.Header>
            {answer.total === 0 ? (
              <Nothing narrowed={narrowed} answer={answer} />
            ) : shown === "names" ? (
              <Names answer={answer} onNarrow={(name) => nav.filter({ q: name, by: null })} />
            ) : (
              <Lines lines={lines.items} />
            )}
            {answer.total > 0 && shown === "lines" && (
              <footer className="panel-foot">
                {lines.pageError && <PageFailed error={lines.pageError} />}
                {lines.more ? (
                  <Button
                    size="small"
                    variant="secondary"
                    loading={lines.paging}
                    onClick={lines.next}
                  >
                    Load older lines
                  </Button>
                ) : (
                  <span>{oldest(answer)}</span>
                )}
              </footer>
            )}
          </Card>
        )}
      </Looked>
    </>
  );
}

/** What stands under the last line: the window's end, or the log's own. */
const oldest = ({ since, kept_since }: NodeLogAnswer) =>
  kept_since && kept_since > since
    ? `This is the oldest line the node still has, from ${fmtDateTime(kept_since)}.`
    : "That is the oldest line in this window.";

function Search({ words, onSettled }: { words: string; onSettled: (q: string) => void }) {
  const [draft, setDraft] = useDraft(words);
  const settled = useQuiet(draft.trim());
  // ONLY A NEWLY SETTLED PHRASE MOVES THE ADDRESS: Back moving the address reseeds the draft,
  // and the phrase still settling must not undo it.
  const last = useRef(settled);
  useEffect(() => {
    if (last.current === settled) return;
    last.current = settled;
    if (settled !== words) onSettled(settled);
  }, [settled, words, onSettled]);
  return (
    <Input
      inputSize="sm"
      type="search"
      value={draft}
      onChange={(e) => setDraft(e.target.value)}
      onClear={() => setDraft("")}
      clearLabel="Clear the search"
      leading={<SearchGlyph size="sm" />}
      placeholder="Search the log"
      aria-label="Search the log: a line has to hold every word"
      width="md"
    />
  );
}

function Nothing({ narrowed, answer }: { narrowed: boolean; answer: NodeLogAnswer }) {
  return (
    <Card.Body padding="md">
      <p className="t-caption">
        {narrowed
          ? "No line in this window matches. Look further back, or at everything it logged."
          : "The node logged nothing in this window."}
        {answer.kept_since && ` Its log begins on ${fmtDateTime(answer.kept_since)}.`}
      </p>
    </Card.Body>
  );
}

/** A line and its key: its instant, and which of that instant's lines it is. */
interface Row {
  key: string;
  line: NodeLogLine;
}

function rowsOf(lines: readonly NodeLogLine[]): Row[] {
  const at = new Map<string, number>();
  return lines.map((line) => {
    const nth = at.get(line.at) ?? 0;
    at.set(line.at, nth + 1);
    return { key: `${line.at}-${String(nth)}`, line };
  });
}

/** What a line says first: what failed, else what it means, else all it says. */
const firstWords = ({ error, detail, said }: NodeLogLine) => error || detail || said || "";

const LINE_COLUMNS: DataGridColumn<Row>[] = [
  {
    key: "time",
    header: "Time",
    shrink: true,
    title: ({ line }) => fmtDateTimeFull(line.at),
    cell: ({ line }) => <TableTextCell>{fmtTime(line.at)}</TableTextCell>,
  },
  {
    key: "level",
    header: "Level",
    shrink: true,
    cell: ({ line }) => <LevelTag level={line.level} />,
  },
  {
    key: "said",
    header: "What it logged",
    floor: "14rem",
    overflow: "truncate",
    phoneLead: true,
    title: ({ line }) => `${line.name} ${firstWords(line)}`.trim(),
    cell: ({ line }) => (
      <>
        <InlineCode>{line.name}</InlineCode> {firstWords(line)}
      </>
    ),
  },
  {
    key: "part",
    header: "Part",
    shrink: true,
    drop: 1,
    cell: ({ line }) => <TableTextCell>{line.component}</TableTextCell>,
  },
];

function Lines({ lines }: { lines: readonly NodeLogLine[] }) {
  const bands = useMemo(() => dayBands(rowsOf(lines), ({ line }) => line.at), [lines]);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  return (
    <DataGrid<Row>
      name="node-log"
      aria-label="What the node logged"
      flush
      serverSorted
      bands={bands}
      rowKey={(row) => row.key}
      rowTone={({ line }) => levelOf(line.level).tone}
      phoneRows="compact"
      expansion={{
        isExpanded: (row) => open.has(row.key),
        onToggle: (row) =>
          setOpen((was) => {
            const next = new Set(was);
            if (!next.delete(row.key)) next.add(row.key);
            return next;
          }),
        label: ({ line }, isOpen) =>
          `${isOpen ? "Hide" : "Show"} the whole of ${line.name} at ${fmtTime(line.at)}`,
        render: ({ line }) => <WholeLine line={line} />,
      }}
      columns={LINE_COLUMNS}
    />
  );
}

function WholeLine({ line }: { line: NodeLogLine }) {
  const items: DescriptionListEntry[] = [["Logged", fmtDateTimeFull(line.at)]];
  if (line.error) items.push(["What failed", line.error]);
  if (line.detail) items.push(["What that means", line.detail]);
  if (line.said) {
    items.push(["All else it says", <CodeBlock key="said" code={line.said} plain wrap copyable />]);
  }
  return <DescriptionList dense items={items} />;
}

const NAME_COLUMNS: DataGridColumn<NodeLogName>[] = [
  {
    key: "level",
    header: "Level",
    shrink: true,
    cell: (n) => <LevelTag level={n.level} />,
  },
  {
    key: "name",
    header: "Name",
    phoneLead: true,
    cell: (n) => <InlineCode>{n.name}</InlineCode>,
  },
  {
    key: "part",
    header: "Part",
    shrink: true,
    drop: 1,
    cell: (n) => <TableTextCell>{n.component}</TableTextCell>,
  },
  {
    key: "lines",
    header: "Lines",
    align: "right",
    shrink: true,
    cell: (n) => <TableNumberCell value={n.lines} format={fmtCount} />,
  },
  {
    key: "first",
    header: "First",
    align: "right",
    shrink: true,
    drop: 2,
    cell: (n) => <TableTextCell>{fmtDateTime(n.first)}</TableTextCell>,
  },
  {
    key: "last",
    header: "Last",
    align: "right",
    shrink: true,
    cell: (n) => <TableTextCell>{fmtDateTime(n.last)}</TableTextCell>,
  },
];

/** Each name once, the worst first as the node counts them; a press narrows the lines to it. */
function Names({ answer, onNarrow }: { answer: NodeLogAnswer; onNarrow: (name: string) => void }) {
  const { names, names_total: all } = answer;
  return (
    <DataGrid<NodeLogName>
      name="node-log-names"
      aria-label="What the node logged, by name"
      flush
      serverSorted
      rows={names}
      rowKey={(n) => `${n.component} ${n.name} ${n.level}`}
      rowTone={(n) => levelOf(n.level).tone}
      onRowActivate={(n) => onNarrow(n.name)}
      columns={NAME_COLUMNS}
      footer={
        all > names.length &&
        `The ${fmtCount(names.length)} that matter most, of ${fmtCount(all)}. A search or a level brings the others.`
      }
    />
  );
}
