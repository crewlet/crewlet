/**
 * Executors.
 *
 * A seat's executor is its harness, running in a box. The turn parks at the
 * launch, and the launch's collection resumes that same turn minutes later —
 * possibly after a restart, possibly on another node — for the engine's check
 * and the reviewer. So there are two sources and they answer different
 * questions: the live projection knows what is in flight right now, and
 * `executors` knows what the store remembers, including executors whose box
 * has already been reclaimed. The screen this replaces showed only the first,
 * so an executor parked on a question with its box gone appeared NOWHERE.
 *
 * # The row, the rail and the page
 *
 * A plain click opens the executor BESIDE the list rather than in place of it.
 * This screen is read while something is in flight, and a reader comparing
 * three parked executors loses the comparison the moment the list navigates
 * away. The path `#/live/executors/{turn_id}` is the executor's OWN page — what
 * a ⌘-click, the rail's `Open ↗` and every link to one executor reach — and it
 * draws that executor alone. It used to draw the whole list with the executor
 * tacked on beneath it, so a link to one landed on a board with it below the
 * fold.
 *
 * # What the page says an executor did
 *
 * Two sources, one per half of its life. While a launch runs, its output is
 * asked of the node that owns it (`executor_tail`, every few seconds, only
 * while the page is open); once the launch is collected its record is deleted
 * and what it did is the launch's own `executor_collected`, with the
 * transcript on it. So an executor that has settled still has a page: it is
 * the turn's collected launches, read from the turn — the record a reader
 * followed the link for.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { emailWords } from "~/app/assistant/fields.ts";
import { emailsKey } from "~/app/crumbs.ts";
import { uiletTone } from "~/ui/primitives.tsx";
import { href, useNavigator } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import {
  Button,
  Callout,
  Card,
  CodeBlock,
  EmptyState,
  EmptyValue,
  Skeleton,
  StatCard,
  StatGroup,
  Tag,
  InlineCode,
  TableDateCell,
  TableEntityCell,
  TableStatusCell,
  TableTextCell,
  type DataGridActivationEvent,
  peekClickHandler,
} from "@crewlethq/ui";
import { PropertiesRail } from "~/app/frame/PropertiesRail.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { plainSeat } from "~/app/frame/cells.tsx";
import { usePageLabels } from "~/app/Shell.tsx";
import { ObjectHeader, type Fact } from "~/app/frame/ObjectHeader.tsx";
import { peekHref, usePeekControls } from "~/app/frame/peekAddress.ts";
import { usePeekNeighbours } from "~/app/frame/PeekHost.tsx";
import {
  CircleQuestionMarkGlyph,
  GlobeGlyph,
  PackageGlyph,
  SquareTerminalGlyph,
} from "@crewlethq/icons/glyphs";
import { useQuery } from "~/lib/useQuery.ts";
import { WITHHELD_WHY, WITHHELD_WORDS, questionWithheld } from "~/lib/access.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { useViewer } from "~/lib/viewer.ts";
import {
  indexOrg,
  nameOfIn,
  parked,
  questionWaits,
  useSeatBadgeOf,
  type NameOf,
} from "~/lib/seats.ts";
import { useRuns } from "~/lib/runs.ts";
import { askedPeople } from "~/lib/runStanding.ts";
import { leftOutWords } from "~/lib/memoryLeftOut.ts";
import { RunQuestionLine } from "~/components/RunQuestion.tsx";
import { deliveredLine, fromPhaseEvent, type PhaseRecord, type PushedRef } from "~/lib/phases.ts";
import { changePath, parseChangeRef, refName } from "~/lib/code.ts";
import { AnswerRunButton } from "~/components/answers.tsx";
import { RunStatus, heldOpen, runTitle, taskTitle } from "./runStatus.tsx";
import { HeldRunSummary } from "./HeldRun.tsx";
import { LiveOutput } from "./trace/Waterfall.tsx";
import { BrowserPanel } from "./browser/BrowserPanel.tsx";
import { BrowserState } from "./browser/BrowserState.tsx";
import { useBrowserWatch } from "./browser/watch.ts";
import { PANEL_TITLE } from "./browser/words.ts";
import { ActivityLog } from "~/components/ActivityLog.tsx";
import { NotContinuedCallout } from "~/components/NotContinued.tsx";
import { turnVerdicts } from "~/lib/sessionLoss.ts";
import {
  elapsedMs,
  fmtBytes,
  fmtDateTime,
  fmtDuration,
  fmtCount,
  fmtTime,
  inTime,
  plural,
  possessive,
  tsKey,
} from "~/lib/format.ts";
import { useNow } from "~/lib/clock.ts";
import { andList } from "~/lib/words.ts";
import { indentJSON } from "~/lib/jsontext.ts";
import { plainText } from "~/lib/markdownText.ts";
import { droppedWords } from "~/lib/dropped.ts";
import { argumentsInPlace, SEALED_RESULT } from "~/lib/withheld.ts";
import type { ArgumentsUnknown } from "~/contract/calls.ts";
import type {
  BridgeCall,
  EventRecord,
  ExecutorAnswerPayload,
  ExecutorEnding,
  ExecutorRow,
  ExecutorStatus,
  ToldCall,
} from "~/protocol/index.ts";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { DelegateWaitNote, DelegatedMark } from "~/components/Delegation.tsx";
import { delegatedRuleOf, delegationWaiting, withDelegateWords } from "~/lib/delegation.ts";
import type { HeldDelegation } from "~/contract/delegated.ts";

/**
 * Whether a person is being waited on by this executor: its question waits on
 * them (`question_waits`, the engine's word: parked on it, or held with it put
 * while the run still works, ADR-0213), and no delegate stands first.
 *
 * A RUN WHOSE ENDING IS DECIDED IS OVER, whatever status it was ended in: the
 * engine says no question of it waits, since an answer has nowhere to go.
 */
function waitsOnAPerson(run: ExecutorRow): boolean {
  return questionWaits(run) && !delegationWaiting(run.held_call);
}

/** Whether a run waiting on a person has stopped to wait: parked, so nothing
 *  of it is doing anything now. A held run still works beside its question. */
function stoppedToWait(run: ExecutorRow): boolean {
  return waitsOnAPerson(run) && parked(run.status);
}

/**
 * The delegation a parked run's held call waits on, or null: put to its
 * delegates first and to no person until they escalate it (ADR-0125). A
 * person who may answer it still can, so its answer stays on the banner.
 */
function withDelegate(run: ExecutorRow): HeldDelegation | null {
  return run.ending || !parked(run.status) ? null : delegationWaiting(run.held_call);
}

/**
 * The facts an executor is recognised by, in ONE order.
 *
 * The page and the rail read this same function, because a reader who peeks
 * an executor and then opens it must not have to re-learn where each fact
 * sits. The STATUS is deliberately not among them: it is the header's own
 * pill, where the tone carries it — spelled once in colour and again in a
 * list, it reads as two different facts about one executor.
 */
function runFacts(run: ExecutorRow, nameOf: NameOf): Fact[] {
  return [
    {
      label: "Seat",
      // THE SEAT'S NAME, LINKED, rather than a chip: a fact wraps inside its
      // two-line clamp, and a chip is one line cut at the track's edge — the
      // seat an executor belongs to read "Agent Fronten…" on a page with room
      // for it three times over. An agent seat by construction: the engine
      // never runs a human seat, so an executor is always an agent's.
      value: nameOf(run.agent_handle) || run.role,
      path: run.agent_handle ? ["company", "org", "seats", run.agent_handle] : undefined,
    },
    { label: "Runs in", value: run.placement },
    { label: "Harness", value: run.harness },
    // THE MEMBER IT WAS LAUNCHED ON, and its model: a fallback at launch runs
    // it on an entry other than the chain's head, and which entry's plan a
    // long launch is spending is the first thing an admin watching it asks.
    // The entry is the company's configuration, which the engine sends an
    // admin alone; every other reader is sent the model, the executor's own
    // fact, and is told that rather than nothing.
    {
      label: "Launched on",
      value: run.provider_key ? (
        <span>
          <InlineCode>{run.provider_key}</InlineCode>
          {run.model ? ` · ${run.model}` : ""}
        </span>
      ) : (
        (run.model ?? "")
      ),
    },
    { label: "Branch", value: run.branch ? <InlineCode>{run.branch}</InlineCode> : "" },
    // NOT "up / reclaimed" as a plain word pair: whether the box still exists
    // is the difference between an executor somebody can answer and one whose
    // work is gone, and `FactLine` drops a fact whose value is empty — so this one
    // is always present and always says which.
    { label: "Box", value: run.box_exists ? "up" : "reclaimed" },
  ];
}

/**
 * When the hold on the box runs out, or null when nothing is holding it.
 *
 * BOTH HALVES OR NEITHER. A TTL with no `paused_at` names no instant, and a
 * `paused_at` carrying a zero TTL is an executor the engine parked with no hold at
 * all rather than one held for no time — the zero is a missing setting, not a
 * deadline in the past, and rendering it as one would tell a reader the box
 * was reclaimed in 1970.
 */
function pauseDeadline(run: ExecutorRow): string | null {
  const paused = tsKey(run.paused_at);
  if (!paused || run.pause_ttl_seconds <= 0) return null;
  return new Date(paused + run.pause_ttl_seconds * 1000).toISOString();
}

/** Why a question is with somebody its run didn't name, after their names. */
function fallbackWords(run: ExecutorRow, seat: string): string {
  if (!run.audience_fallback) return "";
  return run.audience_handles?.length
    ? `, ${possessive(seat)} lead chain: “${run.audience}” isn’t in the chart`
    : `, since nobody leads ${seat}`;
}

/**
 * What a parked executor is waiting for, from whom — and the answer to it.
 *
 * ONE COPY for the page and the rail: the sentences below are the whole of
 * what a reader can DO about a paused executor, and two spellings of them is
 * how one of them comes to describe a chat reply path it does not have.
 *
 * # Answered here, whatever launched it
 *
 * An executor is answered by its TURN (`answer_executor`), which reaches it
 * whatever woke the turn that launched it. The banner used to say how to
 * answer and offer nothing to press: an executor a task assignment launched
 * stores no conversation at all, and one a schedule launched stores its
 * schedule's, which nothing a person writes in chat is ever taken as an answer
 * on, so "the run resumes when the coordinator carries an answer back"
 * described a door with no handle on it. The chat path is still named where
 * there is one (`answerable_in_chat`), as the other way in.
 */
export function AwaitingBanner({
  run,
  now,
  nameOf,
}: {
  run: ExecutorRow;
  now: number;
  nameOf: NameOf;
}) {
  const deadline = pauseDeadline(run);
  const expired = deadline !== null && tsKey(deadline) <= now;
  const seat = nameOf(run.agent_handle) || run.role || run.agent_handle;
  const audience = askedPeople(
    run.audience_handles ?? [],
    run.audience_administrators === true,
    nameOf,
  );
  return (
    <Callout variant="warning">
      <span className="col gap-2 run-awaiting">
        <strong>
          <RunQuestionLine
            question={run.question}
            emails={run.emails}
            empty={
              questionWithheld(run)
                ? "Waiting on a question you can’t see."
                : "The executor asked a question."
            }
          />
        </strong>
        <span className="t-caption">
          {/* WHO IT IS PUT TO, as the engine resolves it against the chart,
              never re-derived here from the harness's own label. */}
          {audience.length > 0
            ? `Put to ${andList(audience)}${fallbackWords(run, seat)}.`
            : "Anyone can answer."}
          {run.answerable_in_chat ? " A reply in the conversation also counts." : ""}
          {deadline && !expired
            ? ` Box held for ${fmtDuration(run.pause_ttl_seconds * 1000)} from ${fmtDateTime(run.paused_at)}, ${inTime(deadline, now)}.`
            : ""}
          {/* THE HOLD IS THE DEADLINE, and a passed one is the fact that
              explains the rest of the screen: the box is reaped, the work in
              it is gone, and answering now launches the executor afresh from
              the question alone. A deadline rendered as "in -3m" would bury that. */}
          {expired
            ? ` The hold expired at ${fmtDateTime(deadline)}. Answering now restarts the work.`
            : ""}
        </span>
        <span className="row gap-2">
          <AnswerRunButton run={run} seat={seat} />
        </span>
      </span>
    </Callout>
  );
}

/**
 * A parked run whose held call is with its delegates: who has it and under
 * which rule, and the answer a person who may give one still can.
 */
export function DelegateBanner({
  run,
  delegation,
  nameOf,
}: {
  run: ExecutorRow;
  delegation: HeldDelegation;
  nameOf: NameOf;
}) {
  const seat = nameOf(run.agent_handle) || run.role || run.agent_handle;
  return (
    <span className="col gap-2">
      <DelegateWaitNote delegation={delegation} name={(h) => nameOf(h) || h} />
      <span className="row gap-2">
        <AnswerRunButton run={run} seat={seat} />
      </span>
    </span>
  );
}

/**
 * What the executor is doing, for one nobody is being waited on by.
 *
 * A REFUSED REPLY IS NO ANSWER: a reply too long for the executor to take
 * closed its question (`answer_refused`), and it is resumed to be told so,
 * with none of the reply. "Answered" there said it carries on with an answer.
 */
export function doingLine(run: ExecutorRow): string {
  // ITS TURN IS OVER and its ending waits on the harness's own passes after it
  // (ADR-2865): the box still works, and holds no slot of the seat.
  if (run.status === "finishing") {
    return "Its turn is over; the harness is wrapping up in its box.";
  }
  if (run.ending) return endingLine(run.ending);
  // A LAUNCH WAITING FOR ROOM ON ITS NODE says so: other runs on the node hold
  // it, and this one starts as they give it back. A resumed turn's next job
  // waits with its run still "resumed", so the status alone would not say it.
  if (run.room_wait_since && (run.status === "launching" || run.status === "resumed")) {
    return `Waiting since ${fmtDateTime(run.room_wait_since)} for room on its node, which other runs hold.`;
  }
  switch (run.status) {
    case "launching":
      return "Setting up the box.";
    case "running":
      // HELD, NOT STUCK: the run waits on work its agent left running, which
      // the hold names ([HeldRunSummary]). Not "its agent has answered": a
      // check's ask or a note's turn has it working again, and the row cannot
      // tell those apart.
      return heldOpen(run)
        ? "Held open for work its agent left running."
        : "The harness is working.";
    case "answered":
      return run.answer_refused
        ? "A reply was too long to take. Resuming to tell the executor."
        : "Answered. Resuming.";
    case "resumed":
      return run.answer_refused
        ? "Resuming to tell the executor a reply was too long to take."
        : "Resuming after an answer.";
    default:
      return "Waiting on a person.";
  }
}

/** The board's counts: runs at work, runs held open for work their agent left
 *  running ([heldOpen]), counted apart so a row and the header agree, and runs
 *  waiting on a person. */
export function boardCounts(rows: readonly ExecutorRow[]): {
  running: number;
  held: number;
  waiting: number;
} {
  const live = rows.filter((r) => r.status === "running" && !r.ending);
  const held = live.filter(heldOpen).length;
  return { running: live.length - held, held, waiting: rows.filter(waitsOnAPerson).length };
}

/**
 * What an executor whose ending is decided is doing: nothing more of its own.
 * The engine is finishing the ending (recording how its turn ended, once the
 * turn's captures have settled) before it deletes the run's record, and the
 * seat's next work waits for that.
 */
function endingLine(ending: ExecutorEnding): string {
  const after =
    "the engine is recording how its turn ended, and the seat takes its next work after.";
  if (ending.stopped_by) return `Stopped by ${ending.stopped_by}; ${after}`;
  if (ending.reason) return `The executor was lost; ${after}`;
  if (ending.keeping_box) {
    return "Its turn is over; the engine is keeping this run's files for its conversation's next message, which waits until they are kept.";
  }
  return `Its turn is over; ${after}`;
}

/**
 * What an executor called over the bridge, in one line.
 *
 * THE COUNT, NOT THE LOG. The rail answers "is this the one I meant, and what
 * is it doing"; two hundred tool calls with their arguments and results is the
 * page's job, and `Open ↗` is one click away.
 */
export function BridgeSummary({ run }: { run: ExecutorRow }) {
  // NOT KNOWN IS NOT NONE — see [BridgeLog]: absent is a log this reader was
  // not sent, and an empty one is an executor that has called nothing, said so.
  if (run.bridge_calls === undefined) return null;
  const calls = run.bridge_calls;
  if (calls.length === 0) {
    return (
      <section className="col gap-2">
        <div className="t-label">Tool calls</div>
        <span className="t-caption">{noCallsWords(run)}</span>
      </section>
    );
  }
  const last = calls[calls.length - 1];
  // EVERY CALL THE RUN MADE, the ones its record dropped from the middle
  // included: the rail's count is the run's, and the log below says which it
  // does not list. AND EVERY FAILURE AMONG THEM, the dropped ones' off the
  // tally the record keeps of them, so the rail's two numbers count one set of
  // calls. That tally cannot tell a held call from one that failed — both are
  // recorded failed — so a held call dropped from the middle counts as a
  // failure here where a listed one does not: the rail errs towards a look.
  const elided = run.bridge_calls_elided ?? 0;
  const failures =
    calls.filter(callFailed).length +
    (run.bridge_elided_calls ?? []).reduce((n, dropped) => n + (dropped.failed ?? 0), 0);
  return (
    <section className="col gap-2">
      <div className="t-label">Tool calls</div>
      <div className="row gap-2 wrap">
        <span className="t-cell">
          {plural(calls.length + elided, "call")} through the MCP bridge
        </span>
        {failures > 0 && <Tag variant="danger">{plural(failures, "failure")}</Tag>}
      </div>
      {elided > 0 && (
        <span className="t-caption">
          {plural(elided, "call")} from the middle {elided === 1 ? "isn’t" : "aren’t"} listed
        </span>
      )}
      {last && (
        <span className="t-caption">
          Last: <InlineCode>{last.name}</InlineCode> · {fmtTime(last.at)}
        </span>
      )}
    </section>
  );
}

/**
 * What the take of a run's harness memory left out, file by file, and of a file it
 * took the rest of, entry by entry. What an
 * applied or dropped take left out also stays on the seat's Memory tab; one the
 * log never held is read here and in a node's own log alone. Nothing where the
 * take left nothing out.
 */
export function MemoryLeftOutSummary({ run }: { run: ExecutorRow }) {
  const left = run.memory_left_out;
  const files = left?.files ?? [];
  const more = left?.more ?? 0;
  if (files.length === 0 && more === 0) return null;
  return (
    <section className="col gap-2">
      <div className="t-label">Memory left out</div>
      {files.map((f) => (
        <span key={`${f.why} ${f.path} ${f.entry ?? ""}`} className="t-caption">
          {f.entry && (
            <>
              <InlineCode>{f.entry}</InlineCode> in{" "}
            </>
          )}
          <InlineCode close=":">{f.path}</InlineCode> {leftOutWords(f)}
        </span>
      ))}
      {more > 0 && <span className="t-caption">and {plural(more, "file")} more</span>}
    </section>
  );
}

/**
 * One executor, beside the list it was found in.
 *
 * # It finds its own row
 *
 * In the durable record, merged with the live projection exactly as the list
 * does ([useRuns]) — because a `peek=run:` arrives from a pasted URL as often
 * as from a row, and the two sources answer different halves: the projection
 * has the executor that launched a second ago, and the store has the one whose
 * box is gone.
 *
 * # What it answers
 *
 * The question it is parked on, the box it is parked in, and who is being
 * waited on — in that order, because an executor nobody is waiting on is one
 * nobody needs to open, and an executor parked on a question is the reason
 * this screen exists at all.
 */
export function RunPeek({ turnId }: { turnId: string }) {
  const now = useNow();
  const nameOf = useNameOf();
  const { runs, data, loading, error, refusal } = useRuns();

  const run = useMemo(() => runs.find((r) => r.turn_id === turnId) ?? null, [runs, turnId]);

  return (
    <>
      {loading && !data && <Skeleton variant="text" rows={6} label="Loading the executor" />}
      <QueryState error={error} refusal={refusal} loading={loading}>
        {/* NOT AN EMPTY RAIL. A turn id that matches no executor is a
            hand-edited URL or one swept past the retention horizon, and naming
            which turn resolved to nothing is more use than a header over no
            executor. */}
        {data && !run && (
          <EmptyState
            size="compact"
            icon={<SquareTerminalGlyph size={32} />}
            title="No executor in flight for this turn"
            description="It may have finished. Its output is on the turn."
          />
        )}
        {run && (
          <>
            <ObjectHeader
              size="peek"
              kind="Executor"
              icon="square-terminal"
              identifier={run.turn_id.slice(0, 8)}
              title={<span {...emailWords(run.emails)}>{runTitle(run)}</span>}
              status={<RunStatus status={run.status} ending={run.ending} hold={run.hold} />}
              facts={runFacts(run, nameOf)}
            />
            <div className="col gap-3">
              <section className="col gap-2">
                <div className="t-label">
                  {waitsOnAPerson(run)
                    ? "Waiting on a person"
                    : withDelegate(run)
                      ? "Waiting on its delegate"
                      : "Doing now"}
                </div>
                {waitsOnAPerson(run) ? (
                  <>
                    <AwaitingBanner run={run} now={now} nameOf={nameOf} />
                    {!stoppedToWait(run) && <p className="t-body">{doingLine(run)}</p>}
                  </>
                ) : withDelegate(run) ? (
                  <DelegateBanner run={run} delegation={withDelegate(run)!} nameOf={nameOf} />
                ) : (
                  <p className="t-body">{doingLine(run)}</p>
                )}
              </section>
              <HeldRunSummary run={run} />

              <section className="col gap-2">
                <div className="t-label">The box</div>
                <PropertiesRail
                  groups={[
                    {
                      properties: [
                        {
                          label: "Owner node",
                          value: run.owner,
                          title: "the node that holds the executor's record",
                        },
                        { label: "Started", value: fmtDateTime(run.started_at) },
                        { label: "Updated", value: fmtDateTime(run.updated_at) },
                        {
                          label: "Ran for",
                          value: fmtDuration(elapsedMs(run.started_at, run.updated_at)),
                          title: "From first to last report",
                        },
                        {
                          label: "Turn",
                          value: <InlineCode>{run.turn_id}</InlineCode>,
                          path: ["live", "turns", run.turn_id],
                        },
                      ],
                    },
                  ]}
                />
              </section>

              <BridgeSummary run={run} />
              <MemoryLeftOutSummary run={run} />
            </div>
          </>
        )}
      </QueryState>
    </>
  );
}

export function Executors() {
  const seatBadge = useSeatBadgeOf();
  const nameOf = useNameOf();
  const now = useNow();
  const { runs: rows, loading, error, refusal } = useRuns();

  // THE ORDER `[` AND `]` WALK is the one on screen, which is this list sorted
  // as the reader left it. Published from the merged rows rather than from the
  // query's own, so the stepper cannot walk past a live executor the store has
  // not written yet — the rail would open on one this list does not show.
  usePeekNeighbours(
    useMemo(() => rows.map((r) => ({ kind: "run" as const, id: r.turn_id })), [rows]),
  );

  const { open: openPeek } = usePeekControls();

  const openRun = useCallback(
    (r: ExecutorRow, e: DataGridActivationEvent) => {
      const go = () => openPeek({ kind: "run", id: r.turn_id });
      // THE GRID HANDS THIS BOTH EVENTS. `peekClickHandler` is the frame's one
      // copy of "which clicks mean elsewhere" and reads a mouse event — ⌘,
      // ctrl, shift, alt and the middle button belong to the browser, which is
      // what keeps the row a real link to the executor's page. The `enter` chord
      // carries no button at all and is never "open elsewhere".
      if (!("button" in e)) {
        go();
        return;
      }
      peekClickHandler(go)?.(e);
    },
    [openPeek],
  );

  const { running, held, waiting } = boardCounts(rows);

  return (
    <>
      <PageActions>
        {
          <>
            {running > 0 && (
              <Tag variant="info" dot>
                {running} running
              </Tag>
            )}
            {held > 0 && (
              <Tag variant="info" dot>
                {held} held open
              </Tag>
            )}
            {waiting > 0 && (
              <Tag variant="warning">{plural(waiting, "executor")} waiting on a person</Tag>
            )}
          </>
        }
      </PageActions>

      {/* The flush Panel is gone: StatGroup draws that surface itself. */}
      <StatGroup columns={4}>
        <StatCard
          icon={<SquareTerminalGlyph size="xs" />}
          label="Running"
          value={running}
          sub="a box is up and working"
        />
        <StatCard
          icon={<SquareTerminalGlyph size="xs" />}
          label="Held open"
          value={held}
          sub="held for work its agent left running"
        />
        <StatCard
          icon={<CircleQuestionMarkGlyph size="xs" />}
          label="Waiting on an answer"
          value={waiting}
          sub={waiting ? "it cannot continue until someone replies" : "nothing is blocked"}
        />
        {/* NO "FAILED" TILE, and its absence is the honest answer rather
            than a gap. A settled executor has no row, so a count of failed
            rows is structurally zero on every company for ever — and a tile
            reading "Failed 0" tells an operator nothing failed, when what is
            true is that this is not where failures are recorded. They are on
            the event stream, as the resumed turn's own events, a
            `executor_failed` naming the reason, or a
            `executor_stopped` naming who stopped it. */}
        <StatCard
          icon={<PackageGlyph size="xs" />}
          label="In the record"
          value={rows.length}
          sub="every executor the fleet still holds a row for"
        />
      </StatGroup>

      {loading && !rows.length && <Skeleton variant="text" rows={4} label="Loading executors" />}
      <QueryState
        error={error}
        refusal={refusal}
        loading={loading}
        empty={
          rows.length
            ? undefined
            : {
                title: "No executor is in flight",
                hint: "What a finished one did is on its turn’s trace.",
              }
        }
      >
        <Card padding="none">
          <DataGrid<ExecutorRow>
            rows={rows}
            rowKey={(r) => r.turn_id}
            onRowActivate={openRun}
            rowHref={(r) => peekHref({ kind: "run", id: r.turn_id })}
            defaultSort="-updated"
            columns={[
              {
                key: "status",
                header: "Status",
                shrink: true,
                sortValue: (r) => r.status,
                // A BADGE, NOT `TableStatusCell`: the engine's seven words are a
                // vocabulary rather than two lifecycle states, and this is the
                // pill the Inbox and Live now draw for the same executor — a third
                // rendering of one status is a third thing to keep in step.
                cell: (r) => {
                  // WITH ITS DELEGATE, nobody asked yet (ADR-0125): the board
                  // says who has it rather than that a person is waited on.
                  const delegation = withDelegate(r);
                  return delegation ? (
                    <Tag variant="info" dot title={withDelegateWords(delegation, nameOf)}>
                      with delegate
                    </Tag>
                  ) : (
                    <RunStatus status={r.status} ending={r.ending} hold={r.hold} />
                  );
                },
              },
              {
                key: "seat",
                header: "Seat",
                // THE TWO COLUMNS A ROW IS RECOGNISED BY keep a width beside a
                // peek; the three that describe the box give way first — see
                // DataGrid's `fitColumns`. At 1280 with an executor open they were
                // drawn one letter wide.
                floor: "9rem",
                sortValue: (r) => r.role || r.agent_handle,
                // NOT `linkedSeat` or `SeatChip`: both are anchors and every row
                // here is one, and an anchor inside an anchor is markup no
                // browser agrees about. The seat is one ⌘-click away from the
                // executor's own page, where it is a link again.
                cell: (r) =>
                  r.role || r.agent_handle ? (
                    <TableEntityCell {...plainSeat({ ...seatBadge(r.role || r.agent_handle) })} />
                  ) : (
                    <EmptyValue label="No seat" />
                  ),
              },
              {
                key: "task",
                header: "Task",
                floor: "10rem",
                // AN EXECUTOR WITH NO TASK RECORDED (or one withheld) sorts last.
                sortValue: (r) => taskTitle(r.task_description) || null,
                // THE WHOLE TASK, in plain words, on hover: the cell says its
                // first line.
                title: (r) => (r.task_description ? plainText(r.task_description) : undefined),
                cell: (r) =>
                  r.task_description ? (
                    <TableTextCell>
                      <span {...emailWords(r.emails)}>{taskTitle(r.task_description)}</span>
                    </TableTextCell>
                  ) : (
                    <EmptyValue label={r.body_withheld ? WITHHELD_WORDS : "No task recorded"} />
                  ),
              },
              {
                key: "agent",
                header: "Harness",
                shrink: true,
                drop: 1,
                sortValue: (r) => r.harness,
                cell: (r) =>
                  r.harness ? (
                    <Tag appearance="outline" monospace>
                      {r.harness}
                    </Tag>
                  ) : (
                    <EmptyValue label="Not recorded" />
                  ),
              },
              {
                key: "where",
                header: "Runs in",
                shrink: true,
                drop: 2,
                sortValue: (r) => r.placement,
                cell: (r) =>
                  r.placement ? (
                    <Tag appearance="outline" monospace>
                      {r.placement}
                    </Tag>
                  ) : (
                    // NOT "—" FOR A LIVE ROW'S SAKE: the projection carries no
                    // placement, so this is genuinely "the store has not
                    // written this row yet" rather than an executor with
                    // nowhere to run, and the dash says the first on hover.
                    <EmptyValue label="Not recorded yet" />
                  ),
              },
              {
                key: "box",
                header: "Box",
                shrink: true,
                drop: 3,
                sortValue: (r) => (r.box_exists ? 1 : 0),
                cell: (r) => (
                  <TableStatusCell
                    glyph={r.box_exists ? "●" : "○"}
                    label={r.box_exists ? "up" : "reclaimed"}
                    title={r.box_exists ? "the sandbox is still there" : "Sandbox reclaimed"}
                    tone={uiletTone(r.box_exists ? "info" : "neutral")}
                  />
                ),
              },
              {
                key: "updated",
                align: "right",
                header: "Updated",
                shrink: true,
                sortValue: (r) => tsKey(r.updated_at || r.started_at),
                cell: (r) => <TableDateCell value={r.updated_at || r.started_at} now={now} />,
              },
            ]}
          />
        </Card>
      </QueryState>
    </>
  );
}

/** A handle as the seat's name, off the one org index every screen reads. */
function useNameOf(): NameOf {
  const org = useOrg();
  return useMemo(() => nameOfIn(indexOrg(org)), [org]);
}

/** The statuses whose launch is running now, so its output is asked of its owner. */
const RUNNING: ExecutorStatus[] = ["launching", "running"];

/**
 * The launches a turn's executor collected — one `executor_collected` per
 * launch, oldest first.
 *
 * WHAT A SETTLED EXECUTOR LEAVES. Its row is deleted once its box is
 * reclaimed, so after collection the only account of what a launch did is the
 * record its collection published, with the transcript on it.
 */
export function collectedRuns(events: readonly EventRecord[] | undefined): PhaseRecord[] {
  return (events ?? [])
    .filter((e) => e.type === "executor_collected")
    .map(fromPhaseEvent)
    .filter((r): r is PhaseRecord => r !== null)
    .sort((a, b) => tsKey(a.at) - tsKey(b.at));
}

/**
 * One executor, on its own page.
 *
 * # Two records, one per half of its life
 *
 * The durable row (`executors`, merged with the live projection exactly as
 * the board does, [useRuns]) while the executor is in flight — its status, its
 * box, the question it is parked on and the bridge's tool log — and each
 * launch's own `executor_collected` once it is collected. The page reads both,
 * because an executor's page is reached from a link long after the turn it
 * names has settled, and "no such executor" is the wrong thing to tell
 * somebody holding a link to one that finished.
 *
 * THE TURN IS ASKED AGAIN when the executor's status moves: a collected
 * launch's own record lands on the turn, and the row leaving the board is the
 * moment it does.
 *
 * THE ROW IS READ AGAIN AT ONCE ON A MOVE OF THE LIVE PUSH: the frame reads
 * the board on each move of a run there, its launch or its status
 * (`lib/runs.ts`), and draws what the record holds when the read lands. The
 * projection names a launch running only off its announcement, which the
 * engine publishes once the launch's record names its browser, so that
 * launch's card and Browser row follow it then rather than on the board's
 * poll. A park is announced before the run's row records it, so that read can
 * find the run not parked yet, and the board's poll draws the park.
 */
export function ExecutorScreen({ turnId }: { turnId: string }) {
  const nav = useNavigator();
  const now = useNow();
  const nameOf = useNameOf();
  const viewer = useViewer();
  const board = useRuns();
  // THE TURN IS THE COMPANY-WIDE TRAIL, an admin's question: everybody else
  // reads the executor's own row, and nothing is asked that would be refused.
  const asksTurn = viewer.admin;
  const turn = useQuery("turn", { turn_id: turnId }, { enabled: asksTurn });

  const run = useMemo(
    () => board.runs.find((r) => r.turn_id === turnId) ?? null,
    [board.runs, turnId],
  );
  const collected = useMemo(() => collectedRuns(turn.data?.events), [turn.data]);
  // AN ANSWER A DELEGATE GAVE is marked with its rule, off the turn's own
  // `executor_answered` (ADR-0125): the newest answer, as the run took it.
  const delegated = useMemo(() => answeredUnderRule(turn.data?.events), [turn.data]);
  // WHAT THE RUNNING LAUNCH DID NOT CONTINUE, as it decided at its start
  // (`executor_launched`): a long run that started fresh says so while it works.
  const verdicts = useMemo(() => turnVerdicts(turn.data?.events), [turn.data]);
  // ITS BROWSER, watched ONCE for the page: the box card's Browser row and the
  // panel read one answer (`browser/watch.ts`). Only of a job with a browser,
  // and only for a reader the run's body is shown to, whom the engine decides
  // it for as it decides a watch; everybody else reads the row's own word. A
  // `replaced` launch reads the board again, as the live output's does.
  const browser = useBrowserWatch(turnId, run?.launch_id ?? "", {
    enabled: Boolean(run?.browser && !run.body_withheld && run.launch_id),
    running: Boolean(run && !run.ending && RUNNING.includes(run.status)),
    row: true,
    onReplaced: board.moved,
  });

  // A STATUS MOVE IS A PUSH, asked as one ([QueryReading.moved]): moves that
  // come while the turn's read is out are answered by one read after it.
  const status = run?.status ?? "";
  const lastStatus = useRef(status);
  const turnMoved = turn.moved;
  useEffect(() => {
    if (lastStatus.current === status) return;
    lastStatus.current = status;
    turnMoved();
  }, [status, turnMoved]);

  // THE NEXT LAUNCH'S BROWSER IS NOT NAMED YET: the record names it with the
  // launch's box, before the run leaves `launching`.
  const unnamed = run !== null && run.browser === undefined && run.status === "launching";

  // WHAT THE EXECUTOR IS CALLED, for the breadcrumb, the browser tab and the
  // palette's recents — the task only, never the header's "No task was
  // recorded", which two executors would wear as two identical recents rows.
  // A collected executor's row is gone, and its task is on the
  // `executor_launched` its launch published, which the turn holds.
  const task = taskTitle(run?.task_description || launchedTask(turn.data?.events));
  const emails = run?.emails || turn.data?.events?.some((e) => !!e.emails);
  usePageLabels(task ? { [turnId]: task, ...(emails ? { [emailsKey(turnId)]: "1" } : {}) } : {});

  // WHO IS READING IS PART OF WHAT THE PAGE WAITS FOR: drawn before the
  // viewer answered, the page mounted the executor's live output, went back to
  // its skeleton once an admin's turn read began, and asked the output again
  // for a launch the first read had moved off.
  const loading =
    (board.loading && !board.data) || viewer.loading || (asksTurn && turn.loading && !turn.data);
  const settled = !run && collected.length > 0;
  const last = collected[collected.length - 1];
  // TWO READS, AND "NONE" NEEDS BOTH. The page is drawn from the executor's
  // record (`executors`) and the turn (`turn`), and only when BOTH answered
  // does finding the executor in neither mean there is none. It used to say
  // "neither holds one" whenever one of them failed, which is a claim about a
  // record the page never read — "could not read" and "none" are opposite
  // answers, so a single failure is named rather than folded into either.
  const answered =
    !board.error && Boolean(board.data) && (!asksTurn || (!turn.error && Boolean(turn.data)));
  const absent = !loading && !run && collected.length === 0;
  const unread =
    board.error && turn.error ? null : board.error ? "board" : turn.error ? "turn" : null;
  // THE HEADER SAYS WHAT THE BODY KNOWS. "No task was recorded" is a fact
  // about an EXECUTOR whose launch carried no task, so it is only worn by one;
  // a turn with no executor is headed as having none, and a page still reading
  // (or missing one of its two sources) claims neither.
  const title = run
    ? runTitle(run)
    : task
      ? task
      : collected.length > 0
        ? "No task was recorded"
        : absent && answered
          ? "No executor"
          : "Executor";
  const seat = run?.agent_handle || last?.role || "";
  // THE TRACE the executor belongs to: its row names it while it is in flight, and
  // the turn's own events do once it is collected.
  const traceId = run?.trace_id || turn.data?.events?.find((e) => e.trace_id)?.trace_id || "";

  return (
    <>
      <ObjectHeader
        kind="Executor"
        icon="square-terminal"
        identifier={turnId.slice(0, 8)}
        title={<span {...emailWords(emails)}>{title}</span>}
        status={
          run ? (
            <RunStatus status={run.status} ending={run.ending} hold={run.hold} />
          ) : settled ? (
            <Tag variant="neutral" dot>
              collected
            </Tag>
          ) : undefined
        }
        facts={
          run
            ? [...runFacts(run, nameOf), ...delegatedFact(delegated)]
            : settled
              ? [
                  { label: "Seat", value: nameOf(seat) },
                  { label: "Harness", value: last?.harness ?? "" },
                  { label: "Launches", value: String(collected.length) },
                  ...delegatedFact(delegated),
                ]
              : []
        }
        actions={
          <>
            {traceId && (
              <Button
                size="small"
                variant="secondary"
                onClick={() => nav.to(["live", "traces", traceId])}
              >
                Trace
              </Button>
            )}
            <Button
              size="small"
              variant="secondary"
              onClick={() => nav.to(["live", "turns", turnId])}
            >
              Turn
            </Button>
          </>
        }
      />
      {loading && <Skeleton variant="text" rows={6} label="Loading the executor" />}
      <QueryState
        error={board.error && turn.error ? board.error : null}
        refusal={board.refusal}
        loading={loading}
      >
        {unread && (
          <Callout variant="warning">
            {unread === "board"
              ? "Couldn’t read the executor’s record. Showing what the turn holds."
              : "Couldn’t read the turn. Showing the executor’s record."}
          </Callout>
        )}
        {absent && answered && (
          <EmptyState
            icon={<SquareTerminalGlyph size={32} />}
            title="No executor for this turn"
            description="The id may be wrong, or the turn is too old."
          />
        )}
        {run && !run.ending && (
          <NotContinuedCallout
            verdicts={verdicts
              .filter((v) => !v.collected && v.launchId === run.launch_id)
              .map((v) => v.verdict)}
          />
        )}
        {run && waitsOnAPerson(run) && <AwaitingBanner run={run} now={now} nameOf={nameOf} />}
        {run && withDelegate(run) && (
          <DelegateBanner run={run} delegation={withDelegate(run)!} nameOf={nameOf} />
        )}
        {/* WHAT IT IS DOING, for an executor that has not stopped to wait: a
            parked executor's banner above already says what it is waiting for. */}
        {run && !stoppedToWait(run) && !withDelegate(run) && (
          <Card>
            <Card.Header icon={<SquareTerminalGlyph size="sm" />}>
              <Card.Title>Doing now</Card.Title>
            </Card.Header>
            {run.body_withheld ? (
              // ITS OUTPUT IS THE SEAT'S TRAIL, asked only by a reader the
              // engine sends the executor's body to (`executor_tail` is decided as
              // the seat's trail is): everybody else is told what it is doing.
              <p className="t-body">
                {doingLine(run)} {WITHHELD_WHY}
              </p>
            ) : !run.ending && RUNNING.includes(run.status) && run.launch_id ? (
              // KEYED BY THE LAUNCH: the row's launch moves to a later one of
              // the same executor, and that launch's view starts empty rather
              // than with the last launch's output above it. A `replaced`
              // answer reads the board again, so the page follows the launch
              // the row holds now rather than waiting out the board's poll.
              <LiveOutput
                key={`${run.turn_id}|${run.launch_id}`}
                turnId={run.turn_id}
                launchId={run.launch_id}
                now={now}
                onReplaced={board.moved}
              />
            ) : !run.ending && RUNNING.includes(run.status) ? (
              <span className="t-caption">Live output appears once the launch is recorded.</span>
            ) : (
              <p className="t-body">{doingLine(run)}</p>
            )}
            {/* WHAT IT IS HELD FOR, under its live output: a held run's
                agent has answered, and this is what keeps the run open. */}
            <HeldRunSummary run={run} />
          </Card>
        )}
        {/* ITS BROWSER, after what it is doing and outside it, so a park keeps
            the last picture in place. Drawn only while a stream can serve the
            launch or the panel holds a picture: otherwise the box card's
            Browser row below says all there is. A replaced launch's last
            picture stays until the next launch's record names its browser,
            and then until that launch answers: not keyed by the launch, as
            the live output is, since the watch moves the panel itself. */}
        {run &&
          !run.body_withheld &&
          run.launch_id &&
          (run.browser === "ready" || (browser.replaced && unnamed)) &&
          (browser.mayOpen || browser.screen.frame !== null) && (
            <Card>
              <Card.Header icon={<GlobeGlyph size="sm" />}>
                <Card.Title>{PANEL_TITLE}</Card.Title>
              </Card.Header>
              <BrowserPanel watch={browser} agent={nameOf(run.agent_handle) || run.role} />
            </Card>
          )}
        {collected.map((record, i) => (
          <CollectedRun key={record.key} record={record} ordinal={i + 1} of={collected.length} />
        ))}
        {run && (
          <Card>
            <Card.Header>
              <Card.Title>The box</Card.Title>
            </Card.Header>
            <PropertiesRail
              groups={[
                {
                  properties: [
                    {
                      label: "Owner node",
                      value: run.owner,
                      title: "the node that holds the executor's record",
                    },
                    // A JOB WITH A BROWSER SAYS SO, in its reader's words.
                    ...(run.browser
                      ? [
                          {
                            label: "Browser",
                            value: <BrowserState row={run.browser} state={browser.latest} />,
                          },
                        ]
                      : []),
                    { label: "Started", value: fmtDateTime(run.started_at) },
                    { label: "Updated", value: fmtDateTime(run.updated_at) },
                    {
                      label: "Ran for",
                      value: fmtDuration(elapsedMs(run.started_at, run.updated_at)),
                      title: "From first to last report",
                    },
                    {
                      label: "Turn",
                      value: <InlineCode>{run.turn_id}</InlineCode>,
                      path: ["live", "turns", run.turn_id],
                    },
                  ],
                },
              ]}
            />
          </Card>
        )}
        {run && <BridgeLog run={run} />}
      </QueryState>
    </>
  );
}

/**
 * The rule the turn's newest answer was given under by a delegate, or null
 * where a person answered it or nothing has.
 */
export function answeredUnderRule(events: readonly EventRecord[] | undefined): number | null {
  const answered = (events ?? [])
    .filter(
      (e) =>
        e.type === "executor_answered" &&
        (e.payload as ExecutorAnswerPayload | undefined)?.outcome !== "withdrawn",
    )
    .sort((a, b) => tsKey(b.timestamp) - tsKey(a.timestamp))[0];
  return answered ? delegatedRuleOf(answered) : null;
}

/** The header's fact for an answer a delegate gave, or none. */
function delegatedFact(rule: number | null): Fact[] {
  return rule === null ? [] : [{ label: "Answered", value: <DelegatedMark rule={rule} /> }];
}

/**
 * The task the newest launch of this turn was given — `executor_launched`'s
 * own `task` — or "" when the turn holds no launch.
 */
export function launchedTask(events: readonly EventRecord[] | undefined): string {
  const started = (events ?? [])
    .filter((e) => e.type === "executor_launched")
    .sort((a, b) => tsKey(b.timestamp) - tsKey(a.timestamp))[0];
  const task = started?.payload?.task;
  return typeof task === "string" ? task : "";
}

/**
 * One collected launch: what it delivered and what it said, off the
 * `executor_collected` record its collection published.
 */
function CollectedRun({
  record,
  ordinal,
  of,
}: {
  record: PhaseRecord;
  ordinal: number;
  of: number;
}) {
  return (
    <Card>
      <Card.Header
        icon={<SquareTerminalGlyph size="sm" />}
        className="card-head-stacked"
        subtitle={`collected ${fmtDateTime(record.at)}${record.launchId ? ` · launch ${record.launchId.slice(0, 8)}` : ""}`}
        actions={record.failed ? <Tag variant="danger">failed</Tag> : undefined}
      >
        <Card.Title>
          {of > 1 ? `What launch ${ordinal} of ${of} did` : "What the executor did"}
        </Card.Title>
      </Card.Header>
      <div className="col gap-3" {...emailWords(record.emails)}>
        <PropertiesRail
          groups={[
            {
              properties: [
                { label: "Harness", value: record.harness },
                {
                  label: "Box",
                  value: record.sandboxId ? <InlineCode>{record.sandboxId}</InlineCode> : "",
                },
                {
                  label: "Delivered",
                  value: deliveredLine(record),
                },
                // WHAT ITS PUSH RECORD SAYS IT MOVED on Gitlet, beside what its
                // report says it delivered: only a launch given a repository
                // it could push to carries the record.
                ...(record.pushedRefs.length > 0 ||
                record.pushedRefsElided > 0 ||
                record.pushedRefsUnread
                  ? [{ label: "Pushed", value: <PushedRefs record={record} /> }]
                  : []),
                {
                  label: "Tokens",
                  value: record.totalTokens > 0 ? fmtCount(record.totalTokens) : "",
                },
                // ONLY A LAUNCH THAT FAILED HAS ONE, so only its row carries
                // the property — a dash under "Error" on every launch that
                // worked reads as a field somebody forgot to fill.
                ...(record.error ? [{ label: "Error", value: record.error }] : []),
              ],
            },
          ]}
        />
        <NotContinuedCallout verdicts={record.notContinued ? [record.notContinued] : []} />
        {record.response.trim() && (
          <div className="col gap-1">
            <span className="t-label">What it reported</span>
            <p className="t-body run-report">{record.response.trim()}</p>
          </div>
        )}
        {record.transcript ? (
          <ActivityLog label="What the executor did" text={record.transcript} />
        ) : (
          <span className="t-caption">The launch&rsquo;s record carries no transcript.</span>
        )}
      </div>
    </Card>
  );
}

/**
 * The refs a launch moved on Gitlet, a chip each — the
 * branch, and the change it heads named by its reference (`web!42`), which
 * opens the change's page. What the record names past them is counted, and a
 * record that could not be read says why rather than reading as "nothing
 * pushed".
 */
export function PushedRefs({
  record,
}: {
  record: Pick<PhaseRecord, "pushedRefs" | "pushedRefsElided" | "pushedRefsUnread">;
}) {
  if (record.pushedRefsUnread) {
    return (
      <span className="t-caption">
        Its push record could not be read: {record.pushedRefsUnread}
      </span>
    );
  }
  return (
    <span className="row gap-1 wrap" aria-label="Pushed refs">
      {record.pushedRefs.map((r) => (
        <PushedRefChip key={`${r.repo}\u0000${r.ref}`} pushed={r} />
      ))}
      {record.pushedRefsElided > 0 && (
        <span className="t-caption">
          +{fmtCount(record.pushedRefsElided)} more its record names
        </span>
      )}
    </span>
  );
}

/** One pushed ref: its repository and branch, then the change it heads, if any. */
function PushedRefChip({ pushed }: { pushed: PushedRef }) {
  const change = parseChangeRef(pushed.change);
  const deleted = /^0+$/.test(pushed.new);
  return (
    <span className="row gap-1 nowrap">
      <Tag appearance="outline" title={deleted ? "Deleted by the executor" : undefined}>
        <span className="mono">
          {pushed.repo}:{refName(pushed.ref).name}
        </span>
      </Tag>
      {change && (
        <a className="t-link mono" href={href(changePath(change.repo, change.number))}>
          {pushed.change}
        </a>
      )}
    </span>
  );
}

/**
 * What an executor actually called over the bridge.
 *
 * THE ONE TOOL LOG WITH NOWHERE ELSE TO LIVE, which is why the engine keeps it
 * on the executor's own durable row: a native tool loop's calls sit on a
 * surface in memory until the turn writes them, while an executor's are made
 * by a process outside the engine, minutes or hours apart and possibly across
 * a restart. Nothing read it, so a resumed executor's whole tool log was
 * answerable and unaskable — and "it called nothing" is exactly the shape the
 * delivery check reads as a turn that did not act.
 *
 * EVERY EXECUTOR IS BRIDGED, so an empty log is a FACT and is said: an
 * executor that has called nothing — not even its submission — is exactly the
 * one a reader opened this page to understand, and a panel that vanished for
 * it read as a page with nothing to show. ABSENT is different: a log this reader was not
 * sent (a live entry whose row is not read yet, a body withheld from them)
 * draws no panel, because "made no calls" would be a claim nobody can make.
 */
export function BridgeLog({ run }: { run: ExecutorRow }) {
  if (run.bridge_calls === undefined) return null;
  const calls = run.bridge_calls;
  const elided = run.bridge_calls_elided ?? 0;
  // AN EMPTY LOG IS AN EMPTY LOG, elision included: the engine drops the
  // MIDDLE of a bounded list and keeps the first and last hundred, so an
  // executor with calls elided always still has calls.
  if (calls.length === 0) {
    return (
      <Card>
        <Card.Header icon={<SquareTerminalGlyph size="sm" />} count={0}>
          <Card.Title>Tool calls</Card.Title>
        </Card.Header>
        <EmptyValue label={noCallsWords(run)} />
      </Card>
    );
  }
  const failures = calls.filter(callFailed).length;
  return (
    <Card>
      <Card.Header
        icon={<SquareTerminalGlyph size="sm" />}
        count={calls.length}
        subtitle="through the MCP bridge, in order"
        actions={
          failures > 0 ? <Tag variant="danger">{plural(failures, "failure")}</Tag> : undefined
        }
      >
        <Card.Title>Tool calls</Card.Title>
      </Card.Header>
      <div className="col gap-2">
        {elided > 0 && (
          // SAID OUT LOUD. The engine bounds the log at 200 and drops the
          // MIDDLE rather than the start, because how an executor began and how
          // it ended are what explain it — and a log that silently skips is a
          // log that lies about what it did. WHAT they were, too, by tool, off
          // the identities the engine keeps of every call it drops.
          <Callout variant="warning">
            {plural(elided, "call")} from the middle {elided === 1 ? "isn’t" : "aren’t"} shown.
            {droppedWords(run.bridge_elided_calls ?? [])}
          </Callout>
        )}
        <div {...emailWords(run.emails)}>
          <BridgeCallGrid calls={calls} told={run.bridge_calls_told ?? []} />
        </div>
      </div>
    </Card>
  );
}

/**
 * Whether the run's record keeps less than a call sent or answered: read off
 * the sizes the engine states beside a cut payload, never off its marker.
 */
function callCut(call: BridgeCall): boolean {
  return Boolean(call.args_bytes) || Boolean(call.output_bytes);
}

/**
 * What an executor with an empty bridge log is said to have done: nothing YET
 * while its launch may still be working, and nothing at all once it has stopped.
 */
function noCallsWords(run: ExecutorRow): string {
  return !run.ending && (run.status === "launching" || run.status === "running")
    ? "No calls through the MCP bridge yet"
    : "Made no calls through the MCP bridge, not even its submission";
}

/**
 * Whether a bridged call failed. A HELD call is recorded failed, since nothing
 * it asked for happened, and is no failure: it is the run's question for a
 * person, as an ask is, and the call they let be made follows it in the log
 * marked approved. Counted as a failure, a run that asked and was approved
 * read as a run whose tool broke.
 */
function callFailed(call: BridgeCall): boolean {
  return Boolean(call.failed) && !call.held;
}

/**
 * One bridged call's two records, formatted.
 *
 * INSIDE the lazy disclosure, and that placement is the point. `useMemo` in
 * the row above would run for every row the moment the log rendered, because
 * `lazy` defers a disclosure's CHILDREN and not its parent's body — so an
 * executor at the engine's bound of two hundred calls parsed every argument and every
 * result, results included, before the reader opened one of them.
 */
function BridgeCallRecords({ call }: { call: BridgeCall }) {
  // JSON TEXT ON THE WIRE, never a decoded map — a large id survives one
  // encoder pass and not two — so it is INDENTED rather than re-encoded.
  // `indentJSON` walks the text and copies every literal across byte for
  // byte, which is what keeps that property while still putting each argument
  // on its own line; its own doc has the rest. The engine records this
  // compactly (`tools.RecordArgs`), so without it the whole call is one line
  // however many arguments it had.
  const args = useMemo(() => indentJSON(call.args ?? ""), [call.args]);
  // WHAT IS SAID IN THEIR PLACE where the log holds no arguments of the call:
  // sealed (a call held for a person's approval, and the one they approved),
  // or not known (arguments the bridge could not parse, `args_unparsed`, which
  // it answered unrun). Each is a call made WITH arguments, so "(none)", what
  // a call made with none is drawn as, is a different call.
  const said = argumentsInPlace({
    held: call.held,
    approved: call.approved,
    argsUnknown: call.args_unparsed ? ("unread" satisfies ArgumentsUnknown) : undefined,
  });
  // A BRIDGED TOOL'S ANSWER is a JSON document as often as the call was, and
  // what is not one comes back untouched.
  const output = useMemo(() => indentJSON(call.output ?? ""), [call.output]);
  return (
    <div className="col gap-2">
      <div className="col gap-1">
        <div className="t-label">Arguments</div>
        {/* A CUT READS AS ONE: the engine keeps a call's arguments and its
            answer to their share of the run's record, and says so beside each
            in a size this reads, so a left-out value is never read as what the
            call sent. */}
        {call.args_bytes ? (
          <span className="t-caption">
            Partly kept: the call sent {fmtBytes(call.args_bytes)}, and each value the run&rsquo;s
            record doesn&rsquo;t keep is marked &ldquo;not kept&rdquo; where it was.
          </span>
        ) : null}
        {/* `plain` DROPS THE HEADER, which is the opposite of what the word
            meant on the block this replaced — there it turned wrapping off,
            which is `wrap` here. The header goes because the disclosure above
            already carries the tool's name and its own copy control.

            WRAPPING STAYS ON, as it is by default, and indenting is what makes
            that the right answer: these arguments used to be called aligned
            JSON, which one minified line never was. Indented, the newlines
            carry the structure and the only thing that can overrun the box is
            one long string value — a line nobody finds the end of, which is
            the case wrapping exists for.

            `focusWhenScrollable` rather than `selectable`: a bridged tool's
            arguments are not this screen's select-all subject, and a tab stop
            in front of each of two hundred short blocks is worse than none.
            The block measures its own box and takes the stop only when it
            actually scrolls, which is a fact about the viewport rather than
            about this call. */}
        <CodeBlock
          plain
          focusWhenScrollable
          label={`${call.name} arguments`}
          code={said || args || "(none)"}
        />
      </div>
      <div className="col gap-1">
        <div className="t-label">{callFailed(call) ? "Error" : "Result"}</div>
        {call.output_bytes ? (
          <span className="t-caption">
            The opening of {fmtBytes(call.output_bytes)}: the rest isn&rsquo;t kept on the
            run&rsquo;s record.
          </span>
        ) : null}
        <CodeBlock
          plain
          focusWhenScrollable
          label={`${call.name} ${callFailed(call) ? "error" : "result"}`}
          code={output || (call.approved ? SEALED_RESULT : "(nothing returned)")}
        />
      </div>
    </div>
  );
}

/**
 * The bridged calls, one row each in the order the run made them: the tool,
 * what became of the call, and when. A row opens in place to its arguments and
 * its answer.
 *
 * A GRID, NOT A LIST OF DISCLOSURES: the columns were a disclosure's title with
 * a spacer, so the times stood wherever each tool's name and tags ended and
 * nothing named them. The records are drawn only while a row is open, so a log
 * at the engine's bound of two hundred parses nothing until it is read.
 */
function BridgeCallGrid({
  calls,
  told,
}: {
  calls: readonly BridgeCall[];
  told: readonly ToldCall[];
}) {
  const rows = useMemo(() => calls.map((call, i) => ({ call, key: `${call.at}:${i}` })), [calls]);
  // BY THE CALL'S PLACE IN THE LOG, the one name a telling has for its call.
  const taken = useMemo(() => new Set(told.map((t) => t.appended)), [told]);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());
  return (
    <DataGrid<{ call: BridgeCall; key: string }>
      name="calls"
      aria-label="Tool calls"
      rows={rows}
      rowKey={(r) => r.key}
      // THE RUN'S OWN ORDER, the bridge's log: no head re-sorts it.
      serverSorted
      // A HELD CALL IS THE RUN'S QUESTION FOR A PERSON, not a failure.
      rowTone={(r) => (callFailed(r.call) ? "danger" : r.call.held ? "warning" : undefined)}
      expansion={{
        isExpanded: (r) => open.has(r.key),
        onToggle: (r) =>
          setOpen((was) => {
            const next = new Set(was);
            if (!next.delete(r.key)) next.add(r.key);
            return next;
          }),
        label: (r, isOpen) =>
          `${isOpen ? "Hide" : "Show"} the arguments and result of ${r.call.name}`,
        render: (r) => <BridgeCallRecords call={r.call} />,
      }}
      phoneRows="compact"
      columns={[
        {
          key: "tool",
          header: "Tool",
          floor: "10rem",
          overflow: "truncate",
          title: (r) => r.call.name,
          phoneLead: true,
          cell: (r) => <InlineCode>{r.call.name}</InlineCode>,
        },
        {
          key: "state",
          header: "State",
          shrink: true,
          cell: (r) => {
            const tags = [
              r.call.held && (
                <Tag key="held" variant="warning">
                  held for approval
                </Tag>
              ),
              r.call.approved && (
                <Tag key="approved" variant="info">
                  approved
                </Tag>
              ),
              // A CALL THAT OUTLIVED ITS JOB, which the round's record took
              // after a relaunch carried the round on: said, so a call charged
              // to no job is not read as one of the job's own.
              r.call.late && (
                <Tag
                  key="late"
                  variant="neutral"
                  title="Its run was replaced before it finished: a call of the round, charged to no launch"
                >
                  finished after a relaunch
                </Tag>
              ),
              // A CALL NOBODY WAITED FOR, given up on by its run's harness or
              // outliving its session: said, so a call its run's session shows
              // with no outcome is not read as one that never ran.
              r.call.abandoned && (
                <Tag
                  key="abandoned"
                  variant="neutral"
                  title="Its run stopped waiting for it before it returned: it ran, and its effect happened"
                >
                  its run stopped waiting for it
                </Tag>
              ),
              // AND ONE THE JOB WORKING AS IT LANDED TOOK INTO ITS SESSION: a
              // continuation of that session is not told it again, so a reader
              // sees why the run went on as if it knew the outcome.
              r.call.appended !== undefined && taken.has(r.call.appended) && (
                <Tag
                  key="told"
                  variant="info"
                  title="It finished after its run stopped waiting for it, and the job working then took its outcome into its session"
                >
                  told to its run while it worked
                </Tag>
              ),
              callFailed(r.call) && (
                <Tag key="failed" variant="danger">
                  failed
                </Tag>
              ),
              callCut(r.call) && (
                <Tag key="cut" variant="neutral">
                  partly kept
                </Tag>
              ),
            ].filter(Boolean);
            return tags.length ? (
              <span className="row gap-1">{tags}</span>
            ) : (
              <span className="t-caption">returned</span>
            );
          },
        },
        {
          key: "at",
          header: "Time",
          align: "right",
          shrink: true,
          title: (r) => fmtDateTime(r.call.at),
          cell: (r) => <span className="t-caption t-num">{fmtTime(r.call.at)}</span>,
        },
      ]}
    />
  );
}
