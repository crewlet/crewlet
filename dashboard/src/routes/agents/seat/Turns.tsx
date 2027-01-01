/**
 * A seat's turns: the settled list, the transcript of each, and where its
 * tokens go.
 *
 * # One seat's, by its handle
 *
 * The list is `turns {seat}`. It was `turns {role}` — a parameter the engine
 * does not read — so this tab listed EVERY seat's turns under one seat's
 * name. The engine resolves a handle to the id the seat's events carry
 * (`seatParam`), which is also what tells two unit seats stamped from one
 * template apart, where a role name cannot.
 *
 * # The list is paged, and its count is what is loaded
 *
 * A page is fifty turns over the whole thirty days the event store keeps,
 * and "Load older" follows the engine's cursor back past it. The header
 * counts the rows loaded — "50+" while an older page exists — because the
 * read counts nothing: it was `.length` of the first page under "the newest
 * 50 this seat took", which a seat with twelve turns contradicted and a seat
 * with four hundred could never get past. It also asked for the read's
 * default WEEK while saying nothing of one.
 *
 * # The running turn is pushed, the settled ones are asked
 *
 * The transcript cards merge the seat's stored phase history with the phases
 * the socket streams and the live call the projection pushes, and they split
 * into "Running now" and the settled list: a running turn changes every
 * couple of hundred milliseconds, and letting that churn sit inside the
 * settled history reflowed whatever the reader was working through. "Running
 * now" LEADS the tab, so a turn in flight is on screen when it opens, and the
 * settled cards follow the table under their own heading ("Transcripts"),
 * because untitled they read as the table's rows repeated.
 */

import { useMemo, useRef } from "react";
import {
  BarList,
  Button,
  Card,
  EmptyState,
  Skeleton,
  Tag,
  TableNumberCell,
  TableDateCell,
} from "@crewlethq/ui";
import { BrainGlyph } from "@crewlethq/icons/glyphs";
import { EmailsWithheld } from "~/components/EmailsWithheld.tsx";
import { href } from "~/app/router.tsx";
import { peekHref } from "~/app/frame/peekAddress.ts";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { TurnWhatCell, UnsettledCell } from "~/app/frame/cells.tsx";
import { PageFailed, QueryState } from "~/components/common.tsx";
import { TurnCard } from "~/components/TurnCard.tsx";
import { fmtCount, plural } from "~/lib/format.ts";
import {
  attempts,
  fromLiveCall,
  fromPhaseEvent,
  groupTurns,
  mergePhases,
  streamedPhases,
  type PhaseRecord,
} from "~/lib/phases.ts";
import { useSettled } from "~/lib/settled.ts";
import { phaseColor, spentOnly } from "~/lib/spend.ts";
import { useClient, useConnection, usePhaseEvents } from "~/lib/store-hooks.ts";
import { TURNS_MAX_DAYS } from "~/contract/wire.ts";
import { openState, runningNow, UNSETTLED } from "~/lib/turns.ts";
import { usePaged } from "~/lib/usePaged.ts";
import { useQuery, withFloor } from "~/lib/useQuery.ts";
import type { Seat } from "~/lib/seats.ts";
import type { AgentRow, EventRecord, TurnRow, TurnsAnswer } from "~/protocol/index.ts";
import { seatSectionId } from "./profile.ts";
import { callsOf, turnById, workTurnsOf } from "~/lib/seatturn.ts";

/** How many turns one page of the list holds — the read's own default. */
export const TURN_PAGE = 50;

const pickTurns = (a: TurnsAnswer) => a.turns ?? [];
const turnRowId = (t: TurnRow) => t.turn_id;
/** The turn list's cursor is `next`, an opaque token handed back as `before` — see `usePaged`. */
const turnsBefore = (a: TurnsAnswer) => a.next ?? "";

/** The window "Where its tokens go" sums: the week the Overview counts. */
export const SPEND_DAYS = 7;

const turnKey = (g: { turnId: string }) => g.turnId;

export function Turns({
  seat,
  agent,
  now,
}: {
  seat: Seat;
  agent: AgentRow | undefined;
  now: number;
}) {
  const handle = seat.handle;
  const phaseEvents = usePhaseEvents();
  // THE SEAT'S OWN LIVE ROW, the one overlay a running turn on this list can
  // be on.
  const running = useMemo(() => (agent ? [agent] : []), [agent]);
  const { connected } = useConnection();
  // THE SEAT'S OWN ID — the one every node derives for its handle, which a
  // durable phase record carries as `agent_id` and the agents push names on
  // this seat's row — and what a streamed phase is matched on, as Live's
  // recent phases match it. It was the ROLE NAME, which two unit seats
  // stamped from one template share and a rename changes, so a sibling's
  // phases streamed into this seat's transcripts. Empty while the push has
  // named no id, and the filter below reads that as "match no phase" rather
  // than "match every phase that named no id".
  const agentId = agent?.agent_id ?? "";
  const { socket } = useClient();
  // EVERY DAY THE STORE KEEPS: named, because the read's default is a week,
  // and a seat's record is the whole of what can still be read.
  const asked = { seat: handle, days: TURNS_MAX_DAYS, limit: TURN_PAGE };
  const list = usePaged(
    useQuery(
      "turns",
      asked,
      // TWENTY SECONDS, the cadence `routes/live/Turns.tsx` gives the same
      // question — a store aggregate with no push behind it.
      { enabled: handle !== "", pollMs: 20_000 },
    ),
    asked,
    (before) => socket.query("turns", withFloor("turns", JSON.stringify({ ...asked, before }))),
    pickTurns,
    turnRowId,
    turnsBefore,
  );
  // The seat's own phase history. Its `live` half is NOT read: the
  // projection pushes it onto the roster, and one fact with two sources on
  // one screen is two facts.
  const history = useQuery("agent", { id: handle }, { enabled: handle !== "" });
  const spend = useQuery(
    "tokens",
    { seat: handle, days: SPEND_DAYS },
    { enabled: handle !== "", pollMs: 60_000 },
  );

  const phases = useMemo<PhaseRecord[]>(() => {
    const stored = (history.data?.llm_history ?? [])
      .map((ev) => fromPhaseEvent(ev as EventRecord))
      .filter((r): r is PhaseRecord => r !== null);
    // The query is answered ONCE, at mount. Every phase that finishes after
    // it — every phase of the turn a reader opened this tab to watch —
    // reaches the tab only here.
    const streamed = streamedPhases(phaseEvents, (r) => agentId !== "" && r.agentId === agentId);
    // EVERY TURN'S CALL IN FLIGHT: the seat may run several turns at once.
    const live = callsOf(agent).map((call) =>
      fromLiveCall(call, agent?.role ?? "", turnById(agent, call.turn_id)),
    );
    // Streamed FIRST so the query's own copy of the same phase wins the key.
    return mergePhases([...streamed, ...stored], live);
  }, [history.data, phaseEvents, agent, agentId]);
  const turns = useMemo(() => groupTurns(phases), [phases]);
  // WHICH OF THESE ARE THE SAME WORK: a turn id names one run, so a trigger
  // that failed without acting and came back is several cards.
  const attempt = useMemo(() => attempts(turns), [turns]);
  // THE ENGINE'S OWN ROW FOR EACH CARD, so a card and the list above it read
  // one turn's start and length off one record.
  const rows = useMemo(() => new Map(list.items.map((t) => [t.turn_id, t])), [list.items]);
  // A TURN IS RUNNING FOR AS LONG AS THE SEAT'S OWN TURN RECORD SAYS IT IS ON
  // IT — the rule the turn's page reads (`routes/live/Turn.tsx`'s `running`)
  // — and not only while one of its phases is in flight. Between a phase's
  // completion and the next one's start the turn has no live phase: the
  // record lands, then the push clears the call, and only then does the next
  // phase begin. Split on the phases alone, the card left Running now for the
  // settled list and came back at every boundary, remounting each time, and
  // the transcript the reader was following shut under them. A group that is
  // between phases is drawn as the running turn it is.
  const onTurns = useMemo(
    () => new Set(workTurnsOf(agent).flatMap((t) => (t.stage ? [t.turn_id] : []))),
    [agent],
  );
  const liveTurns = useMemo(
    () =>
      turns
        .filter((g) => g.live || onTurns.has(g.turnId))
        .map((g) => (g.live ? g : { ...g, live: true })),
    [turns, onTurns],
  );
  const doneTurns = useMemo(
    () => turns.filter((g) => !g.live && !onTurns.has(g.turnId)),
    [turns, onTurns],
  );
  const liveKeys = useMemo(() => liveTurns.map(turnKey), [liveTurns]);
  // The turns this reader has watched RUN, and the phases they watched live.
  // A card is remounted when it crosses from the live region into the
  // settled list — once now, as the turn ends — and its open state goes with
  // it, every phase card's included; so the transcript a reader had open
  // collapsed the moment its last phase landed. Both carry what was open
  // across that crossing. Written during render, as `useSettled` does:
  // adding to a set is idempotent, so a discarded render leaves the same set.
  const watched = useRef<Set<string>>(new Set());
  for (const key of liveKeys) watched.current.add(key);
  const watchedPhases = useRef<Set<string>>(new Set());
  for (const g of liveTurns) {
    for (const p of g.phases) if (p.live) watchedPhases.current.add(p.key);
  }
  const settled = useSettled(doneTurns, turnKey, liveKeys);

  return (
    <div className="col gap-4">
      {/* RUNNING NOW LEADS THE TAB, so a turn in flight is on screen when
          the tab opens: under the fifty-row list it was 2,000px down, and a
          reader who came to watch it saw only the history. */}
      {liveTurns.length > 0 && (
        <section className="col gap-2 live-region" aria-labelledby="prof-turns-live">
          <div className="col">
            <h3 id="prof-turns-live" className="prof-section-title">
              Running now
            </h3>
            <span className="t-caption">Updates as each round is written</span>
          </div>
          {/* THE CARD HOLDS ITS ROOM WHILE THE HISTORY IS ASKED: the push knows only
              the phase running, so the card grows as the phases before it land.
              Reserved, nothing under it moves, and the live phase stays in view. */}
          <div
            className={`col gap-2${history.loading && !history.data ? " prof-live-turn-reading" : ""}`}
          >
            {liveTurns.map((g) => (
              <TurnCard
                key={g.turnId}
                group={g}
                row={rows.get(g.turnId)}
                attempt={attempt.get(g.turnId)}
                defaultOpen
                openPhases={watchedPhases.current}
              />
            ))}
          </div>
        </section>
      )}
      <Card padding="none" id={seatSectionId("tokens")} className="prof-section-mark">
        <Card.Header
          // THE WINDOW AND ITS TOTAL UNDER THE TITLE, as a chart's key is:
          // beside the title and the link, a phone cut all three.
          className="card-head-stacked"
          subtitle={
            spend.data
              ? `${fmtCount(spend.data.totals.total_tokens)} tokens over ${SPEND_DAYS} company days, every node`
              : undefined
          }
          actions={
            <a className="t-link" href={href(["live"], { seat: handle })}>
              All its model activity
            </a>
          }
        >
          <Card.Title as="h3">Where its tokens go</Card.Title>
        </Card.Header>
        {spend.loading && !spend.data && (
          <div className="prof-spend">
            <Skeleton variant="text" rows={5} label="Loading where its tokens go" />
            <Skeleton variant="text" rows={5} />
          </div>
        )}
        <QueryState
          error={spend.error}
          refusal={spend.refusal}
          loading={spend.loading && !spend.data}
        >
          <div className="prof-spend">
            <section aria-label="By phase">
              <h4 className="t-label">By phase</h4>
              <BarList
                data={spentOnly(spend.data?.by_phase ?? []).map((p) => ({
                  id: p.phase,
                  label: p.phase,
                  value: p.total_tokens,
                  display: fmtCount(p.total_tokens),
                  color: phaseColor(p.phase),
                  sub: plural(p.calls, "call"),
                }))}
                emptyLabel="No calls in the window."
              />
            </section>
            <section aria-label="By model">
              <h4 className="t-label">By model</h4>
              <BarList
                data={spentOnly(spend.data?.by_model ?? []).map((m) => ({
                  id: m.model,
                  label: m.model,
                  value: m.total_tokens,
                  display: fmtCount(m.total_tokens),
                  sub: plural(m.calls, "call"),
                }))}
                emptyLabel="No calls in the window."
              />
            </section>
          </div>
        </QueryState>
      </Card>

      {/* THE SETTLED RECORD, ABOVE THE TRANSCRIPT: the paged list a
          reader finds last Tuesday's failed turn in, each row opening it in
          the rail. */}
      <Card padding="none" id={seatSectionId("turns")} className="prof-section-mark">
        <Card.Header
          // WHAT IS LOADED, and a floor while more is: nothing here counts
          // the seat's whole record, so nothing here claims to.
          count={
            list.answers.length > 0 ? `${list.items.length}${list.more ? "+" : ""}` : undefined
          }
          subtitle={`Newest first, last ${TURNS_MAX_DAYS} days`}
        >
          <Card.Title as="h3">Turns</Card.Title>
        </Card.Header>
        <EmailsWithheld said={list.answers.map((p) => p.emails_withheld)} />
        <QueryState error={list.error} refusal={list.refusal} loading={false}>
          <DataGrid
            name="prof-turns"
            // THE HEAD STAYS AND ROWS STAND IN, so the card holds its shape.
            loading={list.loading && list.answers.length === 0}
            rows={list.items}
            rowKey={(t) => t.turn_id}
            // THE ENGINE WALKS THE RECORD NEWEST FIRST, a page at a time: a
            // head that re-sorted the pages loaded would answer a different
            // question under the same arrow, so no head sorts, and a sort an
            // older address carries marks no head as the order in force.
            serverSorted
            sort=""
            rowHref={(t) => peekHref({ kind: "turn", id: t.turn_id })}
            empty={{
              title: "No turns in the record for this seat",
              hint: `Turns from the last ${TURNS_MAX_DAYS} days appear here.`,
            }}
            columns={[
              {
                key: "started",
                align: "right",
                header: "Started",
                shrink: true,
                cell: (t) => <TableDateCell value={t.started_at} now={now} />,
              },
              {
                key: "summary",
                header: "What it did",
                // A TURN STILL RUNNING says what it is doing and what it is
                // on, from the push (`runningNow`) — the store's row for it
                // has neither yet.
                cell: (t) => {
                  const live = runningNow(t, running);
                  return (
                    <TurnWhatCell
                      summary={t.summary}
                      emails={t.emails}
                      withheld={list.answers.some((p) => p.emails_withheld)}
                      item={t.work_item ?? live?.item}
                      doing={live?.words}
                    />
                  );
                },
              },
              {
                key: "iterations",
                align: "right",
                // SELF-ITERATE ROUNDS, and the word says so: a phase's TOOL
                // rounds are on its own card, under their own word.
                header: <span title="Self-iterate rounds">Iterations</span>,
                label: "Iterations",
                shrink: true,
                cell: (t) =>
                  t.complete ? (
                    <TableNumberCell value={t.iterations} format={fmtCount} />
                  ) : (
                    <UnsettledCell />
                  ),
              },
              {
                key: "tokens",
                align: "right",
                header: "Tokens",
                shrink: true,
                cell: (t) =>
                  t.complete ? (
                    <TableNumberCell value={t.total_tokens} format={fmtCount} />
                  ) : (
                    <UnsettledCell />
                  ),
              },
              {
                key: "state",
                // NAMED, like every other column: an empty head over the one
                // column whose tags say what went wrong read as a gap.
                header: "State",
                shrink: true,
                // NOTHING AT ALL for a turn that ended cleanly — not an empty
                // wrapper: a cell with no child nodes is what a phone's card
                // drops (`.crewlet-data-grid__cell:empty`), where an empty span left a
                // "STATE" label alone on a line of every settled turn.
                cell: (t) => {
                  // NO COMPLETION RECORD is running or not settled, read off
                  // the seat's own overlay exactly as the turn's page reads
                  // it ([openState]) — "running" for both disagreed with the
                  // page one click away.
                  const open = openState(t, running, connected);
                  return t.parked || open === "running" || open === "unsettled" || t.failed ? (
                    <span className="row gap-1">
                      {/* A RUNNING TURN IS NOT A ZERO-LENGTH ONE: `complete`
                          tells a turn in flight from one that ended, and a
                          turn waiting on its executor in its box is
                          `parked`, neither. */}
                      {t.parked && (
                        <Tag
                          appearance="outline"
                          title="waiting on its executor, running in its box"
                        >
                          parked
                        </Tag>
                      )}
                      {open === "running" && (
                        <Tag variant="info" title="this seat is running the turn now">
                          running
                        </Tag>
                      )}
                      {open === "unsettled" && (
                        <Tag variant="warning" title={UNSETTLED.title}>
                          {UNSETTLED.word}
                        </Tag>
                      )}
                      {t.failed && <Tag variant="danger">failed</Tag>}
                    </span>
                  ) : null;
                },
              },
            ]}
          />
        </QueryState>
        {/* OLDER TURNS ARE FETCHED, from the cursor the engine answered —
            never reached by a wider page. */}
        {(list.more || list.paging || list.pageError) && (
          <footer className="panel-foot">
            {list.more || list.paging ? (
              <Button size="small" variant="secondary" onClick={list.next} disabled={list.paging}>
                {list.paging ? "Loading…" : "Load older turns"}
              </Button>
            ) : null}
            {/* BESIDE THE CONTROL, which asks the page again. */}
            {list.pageError && <PageFailed error={list.pageError} />}
          </footer>
        )}
      </Card>

      {/* THE SAME TURNS AGAIN, AS TRANSCRIPTS — titled, because without a
          heading the cards read as the table above repeating itself. */}
      <section
        id={seatSectionId("transcripts")}
        className="col gap-2 prof-section-mark"
        aria-labelledby="prof-transcripts"
      >
        <div className="col">
          <h3 id="prof-transcripts" className="prof-section-title">
            Transcripts · newest first
          </h3>
          <span className="t-caption">Each settled turn's phases, as the engine recorded them</span>
        </div>
        {history.loading && !turns.length && (
          <Skeleton variant="text" rows={4} rowHeight={44} label="Loading this seat's turns" />
        )}
        {/* THE QUERY'S OWN STATE, BESIDE THE TURNS RATHER THAN IN PLACE OF
            THEM: only the settled half comes from it, and the running half is
            pushed — so a failed or slow read must not hide the turn happening
            right now. */}
        {history.error && (
          <QueryState error={history.error} refusal={history.refusal} loading={history.loading} />
        )}
        {!history.loading && !history.error && !turns.length && (
          <EmptyState
            size="compact"
            icon={<BrainGlyph size={32} />}
            title="No phases in the record for this seat"
            description="Phases appear once it takes a turn."
          />
        )}
        {settled.pending > 0 && (
          <button className="new-rows" onClick={settled.flush}>
            {plural(settled.pending, "new turn")}. Show
          </button>
        )}
        <div className="col gap-2">
          {settled.items.map((g, i) => (
            <TurnCard
              key={g.turnId}
              group={g}
              row={rows.get(g.turnId)}
              attempt={attempt.get(g.turnId)}
              defaultOpen={(i === 0 && !liveTurns.length) || watched.current.has(g.turnId)}
              openPhases={watchedPhases.current}
            />
          ))}
        </div>
      </section>
    </div>
  );
}
