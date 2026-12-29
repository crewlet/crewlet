/**
 * Live › Now running › Recent phases — every model call the company finished,
 * newest first, one fixed-height row each: every phase's own record, and every
 * launch of an executor's run its collection read off the box.
 *
 * THE ONLY READER OF `phases`. It was a screen of its own, reached as a lens
 * on the turn list, where it drew a second "running now" table of the same
 * calls the running-turn rows above already draw — two answers to "what is
 * running", in two shapes, a hundred pixels apart. The running half is the
 * turn rows now, and this is the settled half: a finished phase never changes
 * again, so the list moves only when the reader asks it to (`useSettled`),
 * and a phase the reader watched running above lands here the moment it
 * completes rather than behind a "new rows" button.
 *
 * A row is a phase, and a phase is one leg of a TURN — so a plain click opens
 * that turn in the rail beside the list, and ⌘-click its page.
 *
 * # A launch is the executor's row
 *
 * A launch of an executor's run is no phase: it is the work of the `execute`
 * round that launched it, which the turn's own page draws inside that round's
 * card. Here it is a row of its own, drawn as the executor's — the round's
 * phase word with the harness that ran it, its harness's own turns where a phase has
 * rounds, what it spent, and the report it wrote back as what its outcome
 * says — so the list says what each run cost and the turn says whose round it
 * was. A phase filter of `execute` keeps both.
 *
 * # One seat, by its id
 *
 * The page is asked for with the seat's HANDLE (`seat=`), which the engine
 * resolves to the id every node derives for it, and the phases that finish
 * while the tab is open are matched on that same id. It was a role name, which
 * two unit seats stamped from one template share — so "this seat's phases"
 * was every such seat's.
 *
 * # Older is the engine's cursor
 *
 * "Load 60 older" asks `phases` again with the `next` the last page carried,
 * and the pager joins the first page to the older ones whenever it moves
 * (`lib/usePaged.ts`).
 * It used to page the event LIST and then read every row back one `event` at
 * a time, because the listing carries no payload: sixty-one round trips for
 * sixty rows, filtered by a role name the listing matched against the actor.
 */

import { useCallback, useMemo } from "react";
import {
  Button,
  Card,
  EmptyState,
  EmptyValue,
  Skeleton,
  Tag,
  TableNumberCell,
  TableDateCell,
  TableEntityCell,
  type DataGridActivationEvent,
  peekClickHandler,
} from "@crewlethq/ui";
import { BrainGlyph, SquareTerminalGlyph } from "@crewlethq/icons/glyphs";
import { EmailsWithheld } from "~/components/EmailsWithheld.tsx";
import { PageFailed, QueryState } from "~/components/common.tsx";
import { CoverageNote } from "~/components/CoverageNote.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import type { DataGridColumn } from "@crewlethq/ui";
import { plainSeat } from "~/app/frame/cells.tsx";
import { usePeekControls } from "~/app/frame/peekAddress.ts";
import { href, useNavigator } from "~/app/router.tsx";
import { useClient, useEngineHealth, usePhaseEvents } from "~/lib/store-hooks.ts";
import { useSettled } from "~/lib/settled.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { usePaged } from "~/lib/usePaged.ts";
import { eventHistoryLabel, firstLine, plural, fmtCount } from "~/lib/format.ts";
import {
  decisionLabel,
  decisionTone,
  fromPhaseEvent,
  mergePhases,
  streamedPhases,
  type PhaseRecord,
} from "~/lib/phases.ts";
import { PhaseTag, uiletTone } from "~/ui/primitives.tsx";
import type { EventRecord, PhasesPage } from "~/protocol/index.ts";
import { failureWords, type SeatBadge } from "~/lib/seats.ts";

/**
 * How many phases one page carries — the first and every "older" one.
 *
 * SIXTY: a phase row carries its whole payload (prompts, response, tool
 * calls), which is what makes it the heaviest page this screen asks for, and
 * sixty is two busy turns' worth on a large seat — enough to see what the
 * company just did without paying for an hour of prompts on every visit.
 */
export const PHASE_PAGE = 60;

const recordKey = (r: PhaseRecord) => r.key;

/** A page's phases, and each phase record's id. */
const phasesOf = (a: PhasesPage) => a.phases ?? [];
const phaseIdOf = (row: EventRecord) => row.id;

/**
 * The cursor to the page after this one, or "" at the start of the record.
 * The engine's is two halves, `before_time` and `before_id`, handed back
 * VERBATIM; carried as their JSON, so the pager holds one opaque string.
 */
const phasesBefore = (a: PhasesPage) =>
  a.exhausted || !a.next?.before_id
    ? ""
    : JSON.stringify({ before_time: a.next.before_time, before_id: a.next.before_id });

/** The two halves a cursor carries, to ask with. */
const phasesCursor = (cursor: string) => JSON.parse(cursor) as PhasesPage["next"];

export function RecentPhases({
  seat,
  agentId,
  phase,
  failed,
  runningKeys,
  seatOf,
  now,
}: {
  /** The seat's handle, or "" for the company. */
  seat: string;
  /** That seat's derived id, which a streamed record is matched on. */
  agentId: string;
  /** One phase, or "" for every phase. */
  phase: string;
  /** Only the phases that failed. */
  failed: boolean;
  /** The phase keys the running-turn rows above are drawing right now. */
  runningKeys: readonly string[];
  /** A record's seat off the chart, from whatever the record names it by. */
  seatOf: (r: PhaseRecord) => SeatBadge;
  now: number;
}) {
  const { socket } = useClient();
  const engine = useEngineHealth();
  const { open: openPeek } = usePeekControls();
  const nav = useNavigator();
  // `phases`, not `events?type=…`: the event listing deliberately never
  // selects the payload, and a phase record without one has no prompts, no
  // response, no tool calls and no decision.
  const asked = useMemo(() => ({ limit: PHASE_PAGE, ...(seat ? { seat } : {}) }), [seat]);
  // A DIFFERENT SEAT IS A DIFFERENT LIST, and its pages are never appended to
  // this one; a first page read again on a reconnect, under phases that
  // finished since, is joined to the pages under it (`lib/usePaged.ts`).
  const first = useQuery("phases", asked);
  const paged = usePaged(
    first,
    asked,
    (cursor) => socket.query("phases", { ...asked, ...phasesCursor(cursor) }),
    phasesOf,
    phaseIdOf,
    phasesBefore,
  );
  const { paging, pageError } = paged;

  const phaseEvents = usePhaseEvents();
  const { records, answeredKeys } = useMemo(() => {
    const stored = paged.items
      .map((row) => fromPhaseEvent(row))
      .filter((r): r is PhaseRecord => r !== null);
    // THE PHASES THAT FINISH AFTER THE PAGE WAS ANSWERED, off the push —
    // matched on the seat's id, the same key the engine narrowed the page by.
    const streamed = streamedPhases(phaseEvents, (r) => !seat || r.agentId === agentId);
    return {
      records: mergePhases([...streamed, ...stored], []),
      answeredKeys: stored.map(recordKey),
    };
  }, [paged.items, phaseEvents, seat, agentId]);

  const shown = useMemo(
    () => records.filter((r) => (!phase || r.phase === phase) && (!failed || r.failed)),
    [records, phase, failed],
  );
  // THE SETTLED LIST DOES NOT SPLICE NEW ROWS IN UNDER A READER — see
  // lib/settled.ts. What IS let in at once is what the reader asked for or
  // was already watching: every row of a page the engine answered (the
  // first, which may land after a restored scroll position, and each older
  // one somebody pressed for), and the phases the running rows above were
  // drawing, which land here the moment they complete. Only a phase another
  // turn finished while the reader was down the list waits behind the button.
  const admitted = useMemo(() => [...runningKeys, ...answeredKeys], [runningKeys, answeredKeys]);
  const settled = useSettled(shown, recordKey, admitted);

  const openRow = useCallback(
    (r: PhaseRecord, e: DataGridActivationEvent) => {
      // NO TURN TO PEEK: the row's own link is the way in, so the click is
      // left to the browser rather than opening an empty rail.
      if (!r.turnId) {
        if (!("button" in e)) nav.to(["live", "events", r.eventId]);
        return;
      }
      const go = () => openPeek({ kind: "turn", id: r.turnId });
      // THE GRID HANDS THIS BOTH EVENTS: the `enter` chord carries no button
      // and is never "open elsewhere"; a mouse click goes through the frame's
      // one copy of which clicks belong to the browser.
      if (!("button" in e)) {
        go();
        return;
      }
      peekClickHandler(go)?.(e);
    },
    [openPeek, nav],
  );

  const columns = useMemo<DataGridColumn<PhaseRecord>[]>(
    () => [
      {
        key: "seat",
        header: "Seat",
        // THE SEAT'S BADGE, as the turn rows above and the Turns grid draw a
        // seat: a phase is always an agent's model call, so the kind is not a
        // question here.
        cell: (r) => {
          const seat = seatOf(r);
          return seat.name ? (
            <TableEntityCell {...plainSeat({ ...seat, kind: "agent" })} />
          ) : (
            <EmptyValue label="No seat" />
          );
        },
        sortValue: (r) => seatOf(r).name,
      },
      {
        key: "phase",
        header: "Phase",
        shrink: true,
        // THE ROUND'S WORD, AND ON A LAUNCH THE HARNESS THAT RAN IT: the badge a
        // phase card wears for a run in a box, so a launch row reads as the
        // executor's run rather than as a second executor.
        cell: (r) =>
          r.launch ? (
            <span className="row gap-1">
              <PhaseTag phase={r.phase} />
              <Tag variant="info" leadingIcon={<SquareTerminalGlyph />}>
                {r.harness || "sandbox"}
              </Tag>
            </span>
          ) : (
            <PhaseTag phase={r.phase} />
          ),
        sortValue: (r) => r.phase,
      },
      {
        key: "outcome",
        header: "Outcome",
        cell: (r) =>
          r.failed ? (
            <Tag variant="danger">{failureWords(r.errorKind).tag}</Tag>
          ) : r.launch ? (
            // A LAUNCH DECIDES NOTHING — its round's record does — so its
            // outcome is that it was collected, and the sentence on it is how
            // it ended where it did not finish, or the report it wrote back.
            <Tag
              variant="neutral"
              title={r.notes || firstLine(r.response) || "It reported nothing"}
            >
              collected
            </Tag>
          ) : r.decision ? (
            // THE WORD, WITH THE SENTENCE ON IT: a pill has a fixed line box,
            // and the gloss inside one would set this column's width for
            // every other row.
            <Tag
              variant={uiletTone(decisionTone(r.phase, r.decision, r.rescueFired))}
              title={decisionLabel(r.phase, r.decision, r.rescueFired)}
            >
              {r.decision}
            </Tag>
          ) : (
            // NOT "done": a settled phase with no decision said nothing of
            // how it went, and a pill would say it for it.
            <EmptyValue label="This phase recorded no decision" />
          ),
        sortValue: (r) => (r.failed ? 0 : 1),
      },
      {
        key: "model",
        header: "Model",
        cell: (r) =>
          r.model ? (
            <span className="mono t-caption truncate">{r.model}</span>
          ) : (
            <EmptyValue label="No model reported for this phase" />
          ),
        sortValue: (r) => r.model,
      },
      {
        key: "rounds",
        // TOOL ROUNDS, the phase's own `rounds_used` — one field, the same
        // quantity from the push and from the record. A launch's are its
        // harness's own turns, which the engine neither made nor timed, and
        // where its harness reported none the cell says so rather than 0.
        header: "Rounds",
        align: "right",
        shrink: true,
        cell: (r) =>
          !r.launch ? (
            <TableNumberCell value={r.roundsUsed} format={fmtCount} />
          ) : r.harnessTurns > 0 ? (
            <TableNumberCell value={r.harnessTurns} format={fmtCount} />
          ) : (
            <EmptyValue label="Its harness reported no turns" />
          ),
        sortValue: (r) => (r.launch ? r.harnessTurns : r.roundsUsed),
      },
      {
        key: "tokens",
        header: "Tokens",
        align: "right",
        shrink: true,
        cell: (r) => <TableNumberCell value={r.totalTokens} format={fmtCount} />,
        sortValue: (r) => r.totalTokens,
      },
      {
        key: "when",
        align: "right",
        header: "When",
        shrink: true,
        cell: (r) => <TableDateCell value={r.at} now={now} />,
        sortValue: (r) => Date.parse(r.at) || 0,
      },
    ],
    [seatOf, now],
  );

  const exhausted = paged.answers.length > 0 && !paged.more;
  const filtering = !!(phase || failed);

  return (
    <Card padding="none" className="live-card">
      <Card.Header
        icon={<BrainGlyph size="sm" />}
        count={settled.items.length}
        subtitle="newest first · open a row for its turn"
      >
        <Card.Title>Recent phases</Card.Title>
      </Card.Header>
      <CoverageNote coverage={paged.answers.map((p) => p.coverage)} what="this list" />
      <EmailsWithheld said={paged.answers.map((p) => p.emails_withheld)} />
      {settled.pending > 0 && (
        <button type="button" className="new-rows" onClick={settled.flush}>
          {plural(settled.pending, "new phase")}. Show
        </button>
      )}
      {first.loading && !first.data ? (
        <Skeleton variant="text" rows={5} rowHeight={44} label="Loading recent phases" />
      ) : first.error ? (
        <QueryState error={first.error} refusal={first.refusal} loading={false} />
      ) : settled.items.length === 0 ? (
        <EmptyState
          size="compact"
          icon={<BrainGlyph size={32} />}
          title={filtering ? "No phase matches these filters" : "No phase has finished yet"}
          description={
            filtering ? "Clear the filters to see every phase." : "Finished phases appear here."
          }
        />
      ) : (
        <DataGrid
          name="phases"
          rows={settled.items}
          columns={columns}
          rowKey={recordKey}
          onRowActivate={openRow}
          // THE TURN, or — for a record the engine named no turn on — the
          // phase's own event, which is still a real page to land on.
          rowHref={(r) =>
            r.turnId ? href(["live", "turns", r.turnId]) : href(["live", "events", r.eventId])
          }
          isFailed={(r) => r.failed}
        />
      )}
      <div className="live-card-foot">
        {exhausted ? (
          <span className="t-caption">Start of the record.</span>
        ) : (
          <>
            <Button
              size="small"
              variant="secondary"
              onClick={paged.next}
              disabled={paging || !paged.more}
              loading={paging}
            >
              {`Load ${PHASE_PAGE} older`}
            </Button>
            <span className="t-caption">{eventHistoryLabel(engine?.event_history_seconds)}</span>
          </>
        )}
        {/* BESIDE THE CONTROL, which asks the page again. */}
        {pageError && <PageFailed error={pageError} />}
      </div>
    </Card>
  );
}
