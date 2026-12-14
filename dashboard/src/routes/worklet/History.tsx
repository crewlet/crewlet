/**
 * Every change to the company's work, over a window you choose.
 *
 * # Where the feed went, and why it needed a page
 *
 * A twenty-row "Recent activity" card sat under every board and every list. It
 * had a time axis nobody could set, no filters at all, and a page size that WAS
 * its count — so on any company busier than twenty rows the number a reader saw
 * was a constant. It answered "what changed" with "here is the last screenful",
 * which is the shape of an answer rather than one.
 *
 * The log is its own question, so it gets the frame every other log in this
 * product wears: a window and the dimensions a reader narrows on in ONE bar,
 * a time axis, then the rows. That frame is `TimeRangePicker` and `Histogram`
 * — the event log's own — because a reader who has learnt one log in this
 * product has learnt this one. The dimensions are pickers in that bar rather
 * than three rails of chips under the chart: a rail per dimension each
 * ending in the same "counts over the rows loaded" was three rows of chrome
 * saying one thing three times, where the rest of Worklet narrows from one
 * compact bar and says what its counts are once. The event log's PAGING
 * belongs to that frame too, and was the one part of it this screen did not
 * borrow: it asked for one page, printed that older changes existed, and told
 * the reader to narrow the window — which is the gesture that reaches FEWER
 * and NEWER rows, the opposite of what they were reaching for.
 *
 * # It is the same component inside a project
 *
 * `#/worklet/history` is this over the company and a project's History lens is
 * this over one container. Written twice they would drift, and the drift would
 * be invisible: both draw rows that look right either way.
 *
 * ONE OF THEM IS A SCREEN AND THE OTHER IS A LENS, and that is the whole of
 * what `embedded` decides. The frame holds ONE coverage slot with one setter
 * (`app/Shell.tsx`), so a body that published it from inside another screen
 * fought that screen's own answer: on `#/worklet/{KEY}?lens=history` both this and
 * `Project` wrote the slot, whichever polled last won, and switching back to
 * the Tasks lens unmounted this one and cleared the slot to nothing over a page
 * still showing a project it had read. So: ONLY A SCREEN PUBLISHES TO THE
 * FRAME. The screen publishes and draws no coverage of its own; the lens
 * publishes nothing and states its own rows' coverage inline, which is exactly
 * what the Tasks lens beside it already does.
 *
 * # The bars are OURS and the rows are the engine's
 *
 * The event log asks the engine for its histogram; this question has no such
 * read — `work_activity` answers with rows — so the axis is bucketed from the
 * pages the screen is holding. That is a different claim from the event log's
 * and it is stated rather than implied: the caption says the bars cover the
 * changes LOADED, the bar says the same about its pickers' counts, once, and
 * `Histogram`
 * takes that scope as a required prop so the sentence a screen reader hears
 * cannot drift from the one on the card. A client-side count dressed as the
 * engine's is the one thing this product never does.
 *
 * # Bookkeeping is not a change
 *
 * A config activation re-declares every project and the tracker records the
 * one thing that moved, the chart epoch. Those rows are folded into one quiet
 * line by the engine ("Org chart re-applied to 3 projects") and the epoch is
 * never printed — see `lib/work.ts` [foldChartReapplies].
 */

import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { href, useParam } from "~/app/router.tsx";
import { usePageCoverage } from "~/app/Shell.tsx";
import { PageFailed, QueryState } from "~/components/common.tsx";
import { Coverage, type CoverageFacts } from "~/components/work.tsx";
import {
  Button,
  Card,
  EmptyValue,
  Skeleton,
  Tag,
  TableKeyCell,
  TimeRangePicker,
} from "@crewlethq/ui";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { ledgerColumns } from "~/components/ledgerGrid.tsx";
import { ChartNoAxesGanttGlyph } from "@crewlethq/icons/glyphs";
import { rangePickerProps } from "~/lib/rangePicker.ts";
import { Histogram, type Bar } from "~/ui/Histogram.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useClient, useOrg } from "~/lib/store-hooks.ts";
import { useViewer } from "~/lib/viewer.ts";
import { indexOrg, kindOfAuthor, seatLookup, useOrgIndex } from "~/lib/seats.ts";
import { useNow } from "~/lib/clock.ts";
import { plural } from "~/lib/format.ts";
import { useTimeRange } from "~/lib/useTimeRange.ts";
import { barsOver, windowParam, type Offer } from "~/lib/range.ts";
import { useCompanyZone } from "~/lib/companyDay.ts";
import {
  changeActor,
  changeLabel,
  changeLabels,
  changeWhole,
  describeChange,
  foldChartReapplies,
  reapplySentence,
  type ChangeLine,
  type LabelContext,
  itemPath,
  subjectItem,
} from "~/lib/work.ts";
import { FEED_PAGE } from "./feed.tsx";
import type { WorkActivityAnswer, WorkActivityRecord } from "~/protocol/index.ts";
import { assisted, authorWords } from "~/lib/attribution.ts";
import { PageToolbar } from "~/app/frame/PageToolbar.tsx";
import { ArrangePicker } from "./toolbar/WorkBar.tsx";
import { ChoiceFace } from "~/ui/SeatAvatar.tsx";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";

/**
 * The window this screen offers.
 *
 * NO `15m` AND NO `1h`. A tracker's pace is a person typing a comment, so a
 * quarter of an hour of it is almost always empty and reads as a log that
 * stopped — where the event log, whose question is "what is happening now",
 * starts there. A week is the fallback for the same reason the audit's is: this
 * is read after the fact.
 *
 * THE HOUR AND THE DAY are the only buckets, because the rows are bounded by a
 * page rather than by the window: a minute bucket over a day is 1,440 bars for
 * at most a hundred changes.
 */
const HISTORY_OFFER: Offer = {
  screen: "worklet.history",
  ranges: ["1d", "7d", "30d", "90d"],
  custom: true,
  fallback: "7d",
  buckets: ["hour", "day"],
};

/**
 * All projects' History lens: every change across the company.
 *
 * NO PROJECT NARROWING HERE. One project's changes are that project's own
 * History lens, a switch away in the trail, and a `project=` key on this page
 * was a second address for the same rows.
 */
export function History() {
  return <HistoryView container="workspace" />;
}

export function HistoryView({
  container,
  embedded = false,
}: {
  /** `workspace`, or `project:KEY`. */
  container: string;
  /**
   * This is a LENS inside another screen rather than the screen itself.
   *
   * It decides two things and they are the same decision twice: who owns the
   * frame's coverage slot (see the module doc) and how much of the log one read
   * asks for — a lens under a header beside two other lenses wants a screenful,
   * and the page, where the log IS the page, wants `FEED_PAGE.page`.
   */
  embedded?: boolean;
}) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const now = useNow();
  const { socket } = useClient();
  const viewer = useViewer();
  // ALIGNED TO THE BUCKET, so the hour in progress is on the chart while it is
  // still being spent and the query changes once per bucket rather than once
  // per second — the rule `lib/range.ts` states for every chart's edges.
  const range = useTimeRange(now, HISTORY_OFFER);
  const [kind, setKind] = useParam("kind", "");
  const [actor, setActor] = useParam("actor", "");
  const limit = embedded ? FEED_PAGE.board : FEED_PAGE.page;

  const params = useMemo(
    () => ({
      container,
      limit,
      // THE AUTHORED INSTANTS, which is what a reader choosing a wall-clock
      // window means — the engine's own `from`/`to` pair rather than a log
      // position, which is a different order and not a time at all.
      from: range.since,
      to: range.until,
      ...(kind ? { kinds: kind } : {}),
      ...(actor ? { actor } : {}),
    }),
    [container, limit, range.since, range.until, kind, actor],
  );
  const state = useQuery("work_activity", params, { pollMs: 60_000 });

  // WHAT THE READER HAS FETCHED PAST THE FIRST PAGE, and the position the next
  // one resumes at. `head` is the first page AS IT WAS when they first asked
  // for an older one — see [loadOlder] for why it is frozen rather than read
  // live from the poll.
  const [head, setHead] = useState<WorkActivityRecord[] | null>(null);
  const [older, setOlder] = useState<WorkActivityRecord[]>([]);
  // WHAT THE OLDER PAGES RESOLVED, kept beside their rows for the same reason
  // the rows are kept: a relation delta names another task by ID and only the
  // answer that carried it resolved that id's key.
  const [olderKeys, setOlderKeys] = useState<Record<string, string>>({});
  const [cursor, setCursor] = useState("");
  const [paging, setPaging] = useState(false);
  const [pageError, setPageError] = useState<string | null>(null);

  // A FILTER CHANGE IS A NEW QUERY, so the pages fetched under the old one go
  // with it — the rule the event log states at length (`routes/live`). Kept
  // they would break three ways at once: rows fetched under the previous kind
  // would stay in a list the server would never have answered, the cursor would
  // go on walking the old query's history, and the frozen head would hold a
  // page of the narrowing the reader has just left.
  //
  // THE WINDOW'S IDENTITY, not its two instants: those are the clock rounded to
  // the bucket, so keyed on them this would fire once an hour and throw away
  // whatever the reader had loaded.
  const windowKey = windowParam(range.window);
  useEffect(() => {
    setHead(null);
    setOlder([]);
    setOlderKeys({});
    setCursor("");
    setPageError(null);
  }, [container, kind, actor, windowKey]);

  const live = useMemo(() => state.data?.records ?? [], [state.data]);
  // DEDUPED, because the two sources can overlap: the first page is re-asked on
  // a poll while the older ones are not, so a change landing between two polls
  // shifts the boundary and a row can arrive down both paths.
  const records = useMemo(() => {
    if (!head) return live;
    const seen = new Set<string>();
    const out: WorkActivityRecord[] = [];
    for (const record of [...head, ...older]) {
      if (seen.has(record.id)) continue;
      seen.add(record.id);
      out.push(record);
    }
    return out;
  }, [head, older, live]);

  // A NON-EMPTY CURSOR IS THE ENGINE'S OWN "there is at least one more":
  // `readActivity` asks for limit+1 rows and mints one only when the extra came
  // back. Never derived from `records.length === limit`, which is wrong on the
  // boundary in both directions.
  const next = head ? cursor : (state.data?.next_cursor ?? "");
  const more = !!next;

  const loadOlder = useCallback(async () => {
    if (!next) return;
    setPaging(true);
    setPageError(null);
    // THE FIRST PAGE IS FROZEN THE MOMENT A SECOND ONE IS ASKED FOR, and that
    // is not caching: the cursor this page resumes at was minted from the last
    // row of the first page at the instant it was read, so a poll that then
    // brings newer rows pushes that row out of the first page and the changes
    // between the two pages belong to NEITHER — a silent hole in the middle of
    // a log, which is the one defect a log may not have. Holding the head still
    // makes the pages one snapshot; the footer says so, and a window or a
    // filter change starts a live one again.
    const base = head ?? live;
    try {
      const page = (await socket.query("work_activity", {
        ...params,
        cursor: next,
      })) as WorkActivityAnswer;
      setHead(base);
      setOlder((prev) => [...prev, ...(page.records ?? [])]);
      setOlderKeys((prev) => ({ ...prev, ...(page.keys ?? {}) }));
      setCursor(page.next_cursor ?? "");
    } catch (err) {
      setPageError(err instanceof Error ? err.message : "query_failed");
    } finally {
      setPaging(false);
    }
  }, [socket, params, next, head, live]);

  // EVERY PAGE'S RESOLUTIONS, with the LIVE answer's last: an id resolves to
  // one key at a time, and a task that has been re-keyed since an older page
  // was fetched should read as what it is called now ([changeLabels]).
  const zone = useCompanyZone();
  const chrome: LabelContext = changeLabels(
    {
      seatName: (handle: string) => index.byHandle.get(handle)?.name ?? handle,
      // WHO IS READING, so a sentence the engine addressed to the seat it woke
      // is re-addressed to whoever is looking at the log. The reader's OWN
      // RECORD's name (their seat when the directory binds them to one, their
      // login when it does not), because the records that carry such a sentence
      // are a person's, and a person subject is keyed on exactly that name
      // (`lib/work.ts` says so where it compares them).
      viewer: viewer.owner,
    },
    [olderKeys, state.data?.keys],
    zone,
  );

  const lines = useMemo(() => foldChartReapplies(records), [records]);

  const bars: Bar[] = useMemo(
    () =>
      barsOver(
        records.map((r) => r.at),
        range.since,
        range.until,
        range.bucket,
      ),
    [records, range.since, range.until, range.bucket],
  );

  // THE PICKERS' COUNTS ARE OVER THE ROWS LOADED, and the bar says so once:
  // the engine answers this question with rows rather than with counts, so an
  // option claiming a total would be a number this screen invented about
  // somebody's company.
  //
  // NULL WHILE NOTHING HAS ANSWERED, never 0: "no change was made by ada" and
  // "we have not asked yet" are different facts, and only the first is one a
  // reader acts on.
  const kinds = useMemo(
    // THE ONE WORD THE PRODUCT HAS FOR A KIND, not the stored one.
    () => tally(records, (r) => r.kind, !!state.data, changeLabel),
    [records, state.data],
  );
  const actors = useMemo(() => {
    // THE FILTER IS ON THE TOKEN (`actor=` is what the engine narrows by),
    // and its LABEL is the person the rows name — see [actorName].
    const person = new Map<string, WorkActivityRecord>();
    for (const r of records) if (r.actor && !person.has(r.actor)) person.set(r.actor, r);
    return tally(
      records,
      (r) => r.actor || "",
      !!state.data,
      (value) => {
        const r = person.get(value);
        const name = (h: string) => index.byHandle.get(h)?.name ?? h;
        return r ? changeActor(r, { seatName: name }) : name(value);
      },
    );
  }, [records, state.data, index]);

  // HOW MUCH IS LOADED, and what the pickers' counts are over, said once and
  // only where a count is: before the first answer the options carry none.
  const loaded =
    records.length > 0
      ? [
          state.data ? "Counts are over the changes loaded" : "",
          `Showing the latest ${records.length.toLocaleString()}`,
        ]
          .filter(Boolean)
          .join(" · ")
      : "";

  return (
    <>
      {/* ONLY A SCREEN PUBLISHES TO THE FRAME — the module doc says why, and a
          COMPONENT rather than a bare call because the rule is conditional and
          a hook cannot be: called with nothing, `usePageCoverage` writes null
          over whatever the enclosing screen published, which is the same
          clobber under a quieter name. */}
      {!embedded && <PublishCoverage answer={state.data} />}

      {/* THE WORK LIST'S ROW (`toolbar/WorkBar.tsx`): the window, then the
          dimensions as the kit's quiet pickers with their captions inside, each
          group one cluster so a narrow row wraps whole groups, and how much is
          loaded quiet at the far end. */}
      <PageToolbar className="work-bar">
        <div className="work-bar-draw">
          <TimeRangePicker size="sm" {...rangePickerProps(range, "Window")} />
        </div>
        <div className="work-chips">
          <FacetPicker name="Kind" all="Any kind" value={kind} onChange={setKind} facets={kinds} />
          <FacetPicker
            name="By"
            all="Anyone"
            value={actor}
            onChange={setActor}
            facets={actors}
            face={(handle) => <ChoiceFace seat={seatLookup(index)(handle)} />}
          />
        </div>
        <div className="work-bar-trail">
          <span className="work-bar-end">
            <span className="work-summary">
              {/* THE LENS STATES ITS OWN ROWS' COVERAGE and the screen does not:
                  the screen's went to the state bar one element up. */}
              {embedded && <Coverage answer={state.data} />}
              {loaded && (
                <span className="truncate" title={loaded}>
                  {loaded}
                </span>
              )}
              {/* THE WAY TO OLDER CHANGES IS THE FOOT'S ALONE, where the rows
                  run out: a second "Load older" here said the same press twice
                  on one screen. The bar says how many are shown. */}
            </span>
          </span>
        </div>
      </PageToolbar>

      <Card>
        <Card.Header icon={<ChartNoAxesGanttGlyph size="sm" />}>
          <Card.Title>When</Card.Title>
        </Card.Header>
        {/* NO `onPick`. The event log's bars narrow the window because its own
            histogram is the engine's, over the whole of it; these are bucketed
            from the pages loaded, so clicking a bar would narrow the window to
            a slice of what happened to be fetched — and the page that came
            back would be a different set from the bar that was clicked. */}
        {/* NO CLAIM BEFORE AN ANSWER: loading draws the chart's place, and a
            failed read draws nothing here, its error being said once below.
            "No change came back" was true of both, and read as the answer. */}
        {records.length === 0 && state.loading ? (
          <Skeleton variant="box" height={96} label="Loading the chart" />
        ) : records.length === 0 && state.error ? null : records.length > 0 ? (
          <Histogram
            bars={bars}
            bucket={range.bucket}
            total={records.length}
            noun="change"
            over="loaded"
            axis
            now={now}
            label="Changes over this window"
          />
        ) : (
          // NOT AN EMPTY CHART, and not an empty CARD either — the frame this
          // screen wears decides this case in both the other logs that wear it
          // (`Activity` puts its empty state inside the card, `Turns` renders a
          // caption), and dropping the card instead would make the whole frame
          // flicker in and out as a reader widens the window. Bars of zero
          // across a window would say the company was quiet; what is true here
          // is that nothing came back at all, which is a different fact and the
          // rows below say what would change it.
          <span className="t-caption">No change came back for this window to chart.</span>
        )}
      </Card>

      <QueryState
        error={state.error}
        refusal={state.refusal}
        loading={state.loading}
        empty={
          records.length
            ? undefined
            : {
                title: "Nothing changed in this window",
                hint: "Widen the window, or remove a filter.",
              }
        }
      >
        <ChangeGrid lines={lines} chrome={chrome} now={now} />
      </QueryState>

      {/* OLDER CHANGES ARE FETCHED, never reached by narrowing. The caption
          this replaces told a reader to narrow the window to see what came
          before this page — which moves the window's newest edge and reaches
          fewer, newer rows. */}
      {(more || paging || pageError || head) && (
        <footer className="panel-foot">
          {more ? (
            <Button
              size="small"
              variant="secondary"
              onClick={() => void loadOlder()}
              disabled={paging}
            >
              {paging ? "Loading…" : "Load older changes"}
            </Button>
          ) : (
            <span>That is the oldest change in this window.</span>
          )}
          {/* BESIDE THE CONTROL, which asks the page again: the cursor it was
              asked from is kept. */}
          {pageError && <PageFailed error={pageError} />}
          <span className="spacer" />
          {/* SAID ONLY ONCE THE HEAD IS HELD, because until then it is not
              true: the first page is re-asked on every poll. */}
          {head && <span>Paused while you page back.</span>}
        </footer>
      )}
      {paging && <Skeleton variant="text" rows={3} label="Loading older changes" />}
    </>
  );
}

/**
 * Hands this screen's answer to the frame, and draws nothing.
 *
 * A COMPONENT RATHER THAN A CALL, because the rule it carries is conditional
 * and a hook may not be: `HistoryView` is a screen on `#/worklet/history` and a
 * lens inside `#/worklet/{KEY}`, and only the first of those owns the frame's one
 * coverage slot. Conditional RENDERING is how React spells a conditional
 * effect.
 */
function PublishCoverage({ answer }: { answer?: CoverageFacts | null }) {
  usePageCoverage(answer);
  return null;
}

/**
 * One dimension of the log, as a picker in the bar.
 *
 * ITS OPTIONS ARE WHAT THE LOADED PAGES HOLD, each with how many of them — the
 * rule the chips it replaced had — and a value on the address that no loaded
 * row carries is still shown as the value, because the kit keeps a value its
 * options do not offer: a narrowing a reader cannot see reads as the whole
 * company's changes.
 */
function FacetPicker({
  name,
  all,
  value,
  facets,
  onChange,
  face,
}: {
  name: string;
  /** What the picker says when nothing is chosen. */
  all: string;
  value: string;
  facets: { value: string; label: string; count: number | null }[];
  onChange: (next: string) => void;
  /** A facet's face, for a facet of people. */
  face?: (value: string) => ReactNode;
}) {
  return (
    <ArrangePicker
      inline
      caption={name}
      value={value}
      ariaLabel={name}
      active={value !== ""}
      onChange={(next) => onChange(String(next))}
      options={[
        { value: "", label: all },
        ...facets.map((f) => ({
          value: f.value,
          label: f.label,
          ...(face ? { leading: face(f.value) } : {}),
          text: f.label,
          description: f.count === null ? undefined : plural(f.count, "change"),
        })),
      ]}
    />
  );
}

/**
 * The log as the kit's grid, on the ledger columns every history reads through
 * (`components/ledgerGrid.tsx`), with which item each change was to.
 */
function ChangeGrid({
  lines,
  chrome,
  now,
}: {
  lines: ChangeLine[];
  chrome: LabelContext;
  now: number;
}) {
  const columns = ledgerColumns<ChangeLine>(
    {
      at: lineAt,
      item: (line) => <ItemKey line={line} />,
      // THE SENTENCE IS THE SHORT FORM OF A CREATE: every field it moved is on the title.
      whatTitle: (line) =>
        line.kind === "record" ? changeWhole(line.record, chrome) : line.projects.join(", "),
      what: (line) =>
        line.kind === "record" ? (
          describeChange(line.record, chrome)
        ) : (
          // THE ENGINE'S OWN BOOKKEEPING, said in the quiet ink so the changes
          // people made stand out around it.
          <span className="muted">{reapplySentence(line.projects)}</span>
        ),
      who: (line) => <ChangeAuthor line={line} chrome={chrome} />,
      whoFits: true,
      // A TURN COLUMN ONLY WHERE A ROW HAS A TURN: a person's change and the
      // engine's bookkeeping carry none, and a column empty on every row was
      // width the sentence needed.
      turn: lines.some((line) => line.kind === "record" && line.record.turn_id)
        ? (line) => (line.kind === "record" ? line.record.turn_id : undefined)
        : undefined,
    },
    now,
  );
  return (
    <DataGrid<ChangeLine>
      name="changes"
      aria-label="Changes, newest first"
      rows={lines}
      rowKey={(line) => (line.kind === "record" ? line.record.id : line.id)}
      columns={columns}
      phoneRows="compact"
    />
  );
}

function lineAt(line: ChangeLine): string {
  return line.kind === "record" ? line.record.at : line.at;
}

function ItemKey({ line }: { line: ChangeLine }) {
  if (line.kind === "record" && line.record.subject_key) {
    return (
      <a className="t-link" href={href(itemPath(subjectItem(line.record)))}>
        <TableKeyCell value={line.record.subject_key} />
      </a>
    );
  }
  return <EmptyValue label="No work item" />;
}

/**
 * The author as every record names them (`iam.ActorFor`), with the credential
 * on the title: `operator_id` is what the write came through, which is the audit
 * trail's half and not a second name for the author.
 */
function ChangeAuthor({ line, chrome }: { line: ChangeLine; chrome: LabelContext }) {
  const index = useOrgIndex();
  if (line.kind !== "record") return <span className="truncate muted">the engine</span>;
  const { record } = line;
  const seat = record.actor ? seatLookup(index)(record.actor) : null;
  return (
    <span className="row gap-1">
      {seat && record.actor_kind !== "system" && (
        <SeatAvatar
          name={seat.name}
          kind={(seat.kind ?? kindOfAuthor(record.actor_kind)) === "human" ? "human" : "agent"}
          avatar={seat.avatar}
          size="xs"
          decorative
        />
      )}
      <span
        className="truncate"
        title={
          record.operator_id && record.actor_kind !== "agent" && !assisted(record.operator_id)
            ? `Written through ${record.operator_id}`
            : undefined
        }
      >
        {/* A WRITE THROUGH THE ASSISTANT is the person's, "with the assistant",
            off the server-set credential; never its grant id. */}
        {authorWords(changeActor(record, chrome), record.operator_id)}
      </span>
      {/* AN OPERATOR IS NEITHER A PERSON NOR AN AGENT, and the tracker records
          which: a write made with an API token carries the token's own name.
          A person and an agent are the ordinary cases and left unmarked: a tag
          on every row separates nothing. */}
      {record.actor_kind === "operator" && (
        <Tag appearance="outline" size="xs">
          {record.actor_kind}
        </Tag>
      )}
    </span>
  );
}

/**
 * How many of each value are on the pages loaded, biggest first.
 *
 * `answered` IS WHAT SEPARATES "none" FROM "not yet". A facet count of null is
 * the rail's own "still in flight"; a zero is a claim about the company. The
 * set of values is what the pages HOLD rather than a closed set, because a
 * change kind is one of thirty-two and an actor is whoever has written — a
 * rail of thirty-two chips, most of them zero, is not a filter.
 */
function tally(
  records: WorkActivityRecord[],
  of: (record: WorkActivityRecord) => string,
  answered: boolean,
  label: (value: string) => string,
): { value: string; label: string; count: number | null }[] {
  const held = new Map<string, number>();
  for (const record of records) {
    const value = of(record);
    if (!value) continue;
    held.set(value, (held.get(value) ?? 0) + 1);
  }
  return [...held.entries()]
    .map(([value, count]) => ({ value, label: label(value), count: answered ? count : null }))
    .sort((a, b) => (b.count ?? 0) - (a.count ?? 0) || a.label.localeCompare(b.label));
}
