import { createContext, createElement, useContext, useMemo, type ReactNode } from "react";
import { decisionTexts, optionTexts } from "./work.ts";
import { tsKey } from "./format.ts";
import { useQuery, type QueryReading } from "./useQuery.ts";
import { useExecutors, useSliceValue } from "./store-hooks.ts";
import type { ExecutorEntry, ExecutorRow, ExecutorStatus, QueryMap } from "~/protocol/index.ts";

/**
 * How often the board, every run's durable record (`executors`), is asked
 * again between moves ([RunsBoardProvider]).
 *
 * THE LIVE PUSH CARRIES EACH RUN'S LAUNCH AND STATUS, NEVER ITS RECORD: a
 * launch, a question and an end as each is announced, and any other status (an
 * answer recorded, a resume, a relaunch, a reseed) only when the projection
 * reads the record back, every 30 s (`livestate.ReconcileInterval`). Each move
 * asks the board at once, and that read draws what the record holds when it
 * lands. A question is announced before the run's row records the park
 * (`sandbox.Coordinator.park`), so that read can find the run not parked yet,
 * and this poll draws the park. What moves on the record alone is this poll's
 * too: an answer somebody else gave until that reconcile pushes it, a decided
 * ending, the bridge's calls, and who a question is put to as a delegate's
 * deadline passes.
 *
 * TWENTY SECONDS, under the reconcile's thirty, so this poll bounds how long a
 * screen offers Answer to a question somebody else answered (a press then is
 * refused, in the engine's words naming who). No shorter: each read lists every
 * run in the coordination store, and a person takes longer to read a question
 * and answer it.
 */
export const RUNS_POLL_MS = 20_000;

/**
 * Every text of an executor's question a reader reads as one message, as
 * `askTexts` is an ask's: a bare `#11` in any of them is placed by what the
 * others name (`TokenScope`).
 *
 * AN EXECUTOR'S QUESTION IS ITS TITLE AND ITS CONTEXT, each its own, on every
 * reader of it: the durable row, the live entry and the record of its answer.
 * Nothing is split out of the question (`components/RunQuestion.tsx`). Several
 * asked at once are each read with it.
 */
export function runAskTexts(
  run: Pick<ExecutorRow, "question" | "question_context" | "decision" | "questions">,
): string[] {
  return [
    run.question ?? "",
    run.question_context,
    ...decisionTexts(run.decision),
    ...(run.questions ?? []).flatMap((q) => [q.question, ...optionTexts(q.options)]),
  ].filter((text) => text.trim() !== "");
}

/**
 * Why an executor's question cannot be answered from what a screen holds, or
 * undefined where it can.
 *
 * AN ANSWER NAMES THE QUESTION IT ANSWERS (`answer_executor{launch_id}`), the one
 * the reader saw, so an executor that moved on to another question refuses it
 * rather than taking it as an answer to that one. A live entry the screen
 * read before the executor's durable row does not name it yet, and an answer
 * pressed then would name nothing.
 */
export function unanswerable(run: Pick<ExecutorRow, "asked_in">): string | undefined {
  return run.asked_in ? undefined : "Reading the executor’s question first.";
}

/**
 * A live projection entry as the executor's row it stands for.
 *
 * The fields the projection has never held are left EMPTY rather than guessed:
 * a placement of `""` is "this node has not written the row yet", and the
 * durable row replaces the whole entry the moment the store catches up. A
 * fabricated `direct` here would be a placement a reader plans against.
 */
function fromLiveBox(box: ExecutorEntry): ExecutorRow {
  return {
    turn_id: box.turn_id,
    agent_handle: box.agent_handle,
    role: box.role,
    // The live projection types its status as a plain string because it
    // mirrors whatever the executor reported; it is the same vocabulary.
    status: box.status as ExecutorStatus,
    // THE ENGINE'S WORD on whether a person is waited on, which a held run's
    // running status does not say (ADR-0213).
    question_waits: box.question_waits,
    // NOT HELD BY THE PROJECTION: no answer read as recorded, declined or taken
    // until the row says so.
    declined_answers: [],
    answer_ids: [],
    answered_by: "",
    answered_at: "",
    answer_taken: false,
    harness: box.harness,
    ...(box.provider_key ? { provider_key: box.provider_key } : {}),
    ...(box.model ? { model: box.model } : {}),
    placement: "",
    // THE BODY AS THE PROJECTION SENT IT: absent where the engine withheld it
    // from this reader, who is told so (`body_withheld`) rather than shown an
    // executor with no task.
    ...(box.task !== undefined ? { task_description: box.task } : {}),
    ...(box.question !== undefined ? { question: box.question } : {}),
    question_context: box.question_context,
    ...(box.decision ? { decision: box.decision } : {}),
    ...(box.questions ? { questions: box.questions } : {}),
    ...(box.body_withheld ? { body_withheld: true } : {}),
    ...(box.emails ? { emails: box.emails } : {}),
    audience: box.audience ?? "",
    // THE PROJECTION HOLDS NO RESOLUTION: who the question is put to is on
    // the durable row alone, which replaces this entry once it is read.
    audience_handles: [],
    audience_administrators: false,
    audience_fallback: false,
    branch: "",
    trace_id: "",
    owner: "",
    box_exists: true,
    paused_at: "",
    pause_ttl_seconds: 0,
    started_at: box.started_at,
    updated_at: box.started_at,
    answerable_in_chat: false,
  };
}

/**
 * The durable record and the live projection, as one list, newest first.
 *
 * ONE ROW PER TURN and the DURABLE row wins: it carries the placement, the
 * branch, the owner and the pause deadline the projection never held, and it
 * is the only one that survives the box being reclaimed. A live entry the
 * store has not caught up with still belongs on screen, which is the other
 * half — an executor that launched two seconds ago is exactly what somebody
 * watching this screen is watching for.
 *
 * ONE FOLD, through [useRuns]: two screens folding "what is in a box" their own
 * way is how they come to disagree about whether anything is. A seat's page
 * that read the live push alone said its executor asked to call a tool, with
 * the answer beside it, while Live, reading the durable row the answer had
 * already settled, said nobody was waiting.
 */
function mergeRuns(durable: ExecutorRow[], live: ExecutorEntry[]): ExecutorRow[] {
  const byTurn = new Map<string, ExecutorRow>();
  for (const run of durable) byTurn.set(run.turn_id, run);
  for (const box of live) {
    if (byTurn.has(box.turn_id)) continue;
    byTurn.set(box.turn_id, fromLiveBox(box));
  }
  return [...byTurn.values()].sort(
    (a, b) => tsKey(b.updated_at || b.started_at) - tsKey(a.updated_at || a.started_at),
  );
}

/**
 * What the live push says of every run, as a value that changes exactly when
 * one MOVES: its launch, its status or whether its question waits on a person
 * changes (a held run's question is put while it still runs, ADR-0213), or it
 * comes or goes.
 *
 * NOTHING ELSE IS A MOVE: the push's other fields (a question's words, when a
 * box paused) are the record's to say, and a push saying what the last one
 * said is no news. Nor is a push that goes on disagreeing with the row: one
 * read answers a move, whatever the row then says.
 */
function runMoves(live: readonly ExecutorEntry[]): string {
  return live
    .map((run) =>
      JSON.stringify([run.turn_id, run.launch_id ?? "", run.status, run.question_waits === true]),
    )
    .sort()
    .join("\n");
}

/**
 * The board: every run's durable record, as the frame reads it, and `moved`
 * for a push a screen follows itself that says a run moved (a launch's stream
 * naming it replaced), asked as the push's own moves are.
 */
type Board = QueryReading<QueryMap["executors"]>;

const Reading = createContext<Board | null>(null);

/**
 * Read the board ONCE for the tab, for every screen that draws a run: the
 * Executors board, an executor's page and rail, Live now, Home's Executors
 * widget, a seat's page and its peek, an answer's pane and dialog, and the
 * attention queue Home and the Inbox draw. The frame mounts it
 * (`FrameReadings`, `app/Shell.tsx`).
 *
 * ONE READ PER TAB, however many of those are open: a read each is two or three
 * reads of one record on most screens, at every poll and every move. Asked
 * again on each move of a run on the live push ([runMoves]), once a move, with
 * the moves that come while a read is out answered by one read after it
 * (`refetchOnMove`), and between moves every [RUNS_POLL_MS].
 */
export function RunsBoardProvider({ children }: { children: ReactNode }) {
  const moves = useSliceValue(["executors"], (s) => runMoves(s.executors));
  const { data, loading, error, refusal, detail, refetch, moved } = useQuery(
    "executors",
    undefined,
    { pollMs: RUNS_POLL_MS, refetchOnMove: moves },
  );
  // ONE VALUE PER ANSWER, so a move that only asks again redraws no reader.
  const board = useMemo<Board>(
    () => ({ data, loading, error, refusal, ...(detail ? { detail } : {}), refetch, moved }),
    [data, loading, error, refusal, detail, refetch, moved],
  );
  return createElement(Reading.Provider, { value: board }, children);
}

/**
 * The board, as the frame read it: for a reader of the durable rows alone (the
 * attention queue, an answer's fate).
 *
 * THROWS OUTSIDE ONE rather than asking for itself, as `useInboxCounts` does:
 * a fallback read here is the per-screen read the frame's exists to remove,
 * and it would work, so nothing would say so.
 */
export function useRunsBoard(): Board {
  const board = useContext(Reading);
  if (board === null) {
    throw new Error(
      "useRunsBoard() outside a RunsBoardProvider: the frame mounts one (FrameReadings, app/Shell.tsx), and a suite that mounts a screen without the frame mounts one around it",
    );
  }
  return board;
}

/**
 * Every run, as the frame's board and the live push fold them ([mergeRuns]):
 * the one reading of "what is in a box" every screen that draws a run takes,
 * with whatever the engine states about each for this reader (`put_to_you`,
 * `may_answer`, `needs_you`) on its durable row, beside the board's own state.
 */
export function useRuns(): Board & { runs: ExecutorRow[] } {
  const board = useRunsBoard();
  const live = useExecutors();
  const runs = useMemo(() => mergeRuns(board.data?.runs ?? [], live), [board.data, live]);
  return useMemo(() => ({ ...board, runs }), [board, runs]);
}
