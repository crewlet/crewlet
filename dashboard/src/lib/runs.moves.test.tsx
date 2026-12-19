/**
 * Every screen that draws a run follows the live push's moves, through the
 * frame's one read of the board (`RunsBoardProvider`).
 *
 * The durable row wins the fold, so a screen shows what the push moved only
 * once the board is read again: on each move of a run on the push, its launch,
 * its status or whether its question waits changing, or the run coming or
 * going, once a move. Moves that
 * come while a read is out cost one read after it, and the board is one read
 * for the tab however many screens draw it. The poll never comes round here:
 * the clock is faked and never moved, so every read is a move's. Each case
 * states the most reads it makes, and its fake engine fails it past them
 * (`test/readBound.tsx`), so a screen asking once per render fails by its
 * count rather than spinning.
 */

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { ReactNode } from "react";

import { ClientContext } from "./store-hooks.ts";
import { RunsBoardProvider, useRuns, useRunsBoard } from "./runs.ts";
import { questionWaits } from "./seats.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { ExecutorEntry, ExecutorRow, ExecutorStatus } from "~/protocol/index.ts";
import { readBound } from "~/test/readBound.tsx";
import { settled } from "~/test/settle.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

/** A run's durable row, on launch, in status. */
function row(turn: string, launch: string, status: ExecutorStatus, question = ""): ExecutorRow {
  return {
    turn_id: turn,
    launch_id: launch,
    agent_handle: "ada",
    role: "SWE",
    status,
    question_waits: status === "awaiting_clarification" || status === "reseed",
    answer_taken: false,
    declined_answers: [],
    answer_ids: [],
    answered_by: "",
    answered_at: "",
    harness: "claude",
    placement: "direct",
    task_description: "Ship it",
    question,
    question_context: "",
    audience: "",
    audience_handles: [],
    audience_fallback: false,
    branch: "",
    trace_id: "",
    owner: "node-0",
    box_exists: true,
    paused_at: "",
    pause_ttl_seconds: 0,
    started_at: "2026-06-15T12:00:00Z",
    updated_at: "2026-06-15T12:05:00Z",
    answerable_in_chat: false,
  };
}

/** The same run as the live push carries it. */
function pushed(turn: string, launch: string, status: string, owner = "node-0"): ExecutorEntry {
  return {
    turn_id: turn,
    role: "SWE",
    agent_handle: "ada",
    agent_id: "a-ada",
    harness: "claude",
    sandbox_id: "box-1",
    status,
    question_waits: status === "awaiting_clarification" || status === "reseed",
    started_at: "2026-06-15T12:00:00Z",
    question_context: "",
    launch_id: launch,
    owner,
  };
}

/** A screen that draws every run, as the board, Live now and a seat's page do. */
function Runs({ name }: { name: string }) {
  const { runs } = useRuns();
  return (
    <ul aria-label={name}>
      {runs.map((run) => (
        <li key={run.turn_id}>
          {[run.turn_id, run.status, run.question].filter(Boolean).join(" ")}
        </li>
      ))}
    </ul>
  );
}

/** A reader of the durable rows alone, as the attention queue is. */
function Waiting() {
  const { data } = useRunsBoard();
  const waiting = (data?.runs ?? []).filter((run) => run.status === "awaiting_clarification");
  return <p aria-label="waiting">{waiting.map((run) => run.turn_id).join(" ")}</p>;
}

/** A screen that says whose question waits on a person, as a seat's notice does. */
function Asking() {
  const { runs } = useRuns();
  return (
    <p aria-label="asking">
      {runs
        .filter(questionWaits)
        .map((run) => run.turn_id)
        .join(" ")}
    </p>
  );
}

const drawn = (name: string) =>
  [...screen.getByRole("list", { name }).querySelectorAll("li")].map((li) => li.textContent);

/**
 * Mount `readers` under the board, over a push holding `live` and an engine
 * whose record is `rows` when a read is answered. A read asked while `hold` is
 * on waits for `release`; one past `most` fails the case.
 */
async function mount(
  most: number,
  readers: ReactNode,
  { rows, live }: { rows: ExecutorRow[]; live: ExecutorEntry[] },
) {
  const store = new Store();
  store.applyExecutors(live);
  const socket = new LiveSocket(store);
  const bound = readBound("the board", most);
  const engine = { rows, hold: false, held: [] as (() => void)[] };
  socket.query = ((what: string): Promise<unknown> => {
    if (what !== "executors") {
      return Promise.reject(new Error(`these cases ask nothing but the board: ${what}`));
    }
    bound.read();
    const answer = () => ({ runs: engine.rows });
    if (!engine.hold) return Promise.resolve(answer());
    return new Promise((resolve) => engine.held.push(() => resolve(answer())));
  }) as typeof socket.query;
  const view = render(
    <ClientContext.Provider value={{ store, socket }}>
      <RunsBoardProvider>
        {readers}
        {bound.tripwire}
      </RunsBoardProvider>
    </ClientContext.Provider>,
  );
  await settled(bound.reads);
  return {
    engine,
    reads: bound.reads,
    rerender: (next: ReactNode) =>
      view.rerender(
        <ClientContext.Provider value={{ store, socket }}>
          <RunsBoardProvider>
            {next}
            {bound.tripwire}
          </RunsBoardProvider>
        </ClientContext.Provider>,
      ),
    /** The live push says `entries`, and whatever it asks has been answered. */
    push: async (...entries: ExecutorEntry[]) => {
      await act(async () => store.applyExecutors(entries));
      await settled(bound.reads);
    },
    /** The held reads are answered, from the record as it stands now. */
    release: async () => {
      engine.hold = false;
      const held = engine.held.splice(0);
      await act(async () => held.forEach((answer) => answer()));
      await settled(bound.reads);
    },
  };
}

// A PUSH'S MOVE ASKS THE BOARD AGAIN AT ONCE, and the screen draws what the
// record holds when that read lands. The durable row wins the fold, and it said
// running; here the engine has recorded the park by then, so the screen draws
// it and its question with the clock never moved by a poll. (A park is
// announced before the run's row records it, so a move's read can find the run
// not parked yet, and the poll draws the park then.)
//
// Mutation: drop `refetchOnMove` from the board's read, and the screen draws
// the run running until RUNS_POLL_MS has passed.
test("a push's move reads the board again at once, drawing the park the record holds", async () => {
  const page = await mount(2, <Runs name="runs" />, {
    rows: [row("turn-1", "job-1", "running")],
    live: [pushed("turn-1", "job-1", "running")],
  });
  expect(drawn("runs")).toEqual(["turn-1 running"]);
  page.engine.rows = [row("turn-1", "job-1", "awaiting_clarification", "Ship it on Friday?")];
  await page.push(pushed("turn-1", "job-1", "awaiting_clarification"));
  expect(drawn("runs")).toEqual(["turn-1 awaiting_clarification Ship it on Friday?"]);
  expect(page.reads(), "one read at mount and one for the park").toBe(2);
});

// A MOVE IS A RUN'S LAUNCH OR STATUS CHANGING, OR THE RUN COMING OR GOING, and
// costs one read. A redraw, a push saying what the last one said and a push
// moving nothing else (the node it names) ask nothing.
//
// Mutations: key a move on the status alone, and the launch's move asks
// nothing; ask on every render, and the fifth read fails the case.
test("each move costs one read, and a redraw or a push that moved nothing costs none", async () => {
  const page = await mount(4, <Runs name="runs" />, {
    rows: [row("turn-1", "job-1", "running")],
    live: [pushed("turn-1", "job-1", "running")],
  });
  page.rerender(<Runs name="runs again" />);
  await settled(page.reads);
  await page.push(pushed("turn-1", "job-1", "running"));
  await page.push(pushed("turn-1", "job-1", "running", "node-1"));
  expect(page.reads(), "a redraw and two pushes that moved nothing").toBe(1);
  page.engine.rows = [row("turn-1", "job-2", "running")];
  await page.push(pushed("turn-1", "job-2", "running", "node-1"));
  expect(page.reads(), "the launch's move").toBe(2);
  page.engine.rows = [row("turn-1", "job-2", "running"), row("turn-2", "job-3", "running")];
  await page.push(pushed("turn-1", "job-2", "running"), pushed("turn-2", "job-3", "running"));
  expect(page.reads(), "a run coming").toBe(3);
  page.engine.rows = [row("turn-2", "job-3", "running")];
  await page.push(pushed("turn-2", "job-3", "running"));
  expect(page.reads(), "a run going").toBe(4);
  expect(drawn("runs again")).toEqual(["turn-2 running"]);
});

// MOVES THAT COME WHILE A READ IS OUT COST ONE READ AFTER IT. The read out was
// sent before them, so its answer may not hold them, and asking again over it
// for each would leave the board unread for as long as the moves kept coming.
//
// Mutations: ask again on each move whatever is out, and the burst's reads
// pass the case's three; drop the read after the one out, and the screen keeps
// what that read found.
test("a burst of moves while a read is out costs one read after it", async () => {
  const page = await mount(3, <Runs name="runs" />, {
    rows: [row("turn-1", "job-1", "running")],
    live: [pushed("turn-1", "job-1", "running")],
  });
  page.engine.hold = true;
  await page.push(pushed("turn-1", "job-1", "awaiting_clarification"));
  await page.push(
    pushed("turn-1", "job-1", "awaiting_clarification"),
    pushed("turn-2", "job-2", "launching"),
  );
  await page.push(
    pushed("turn-1", "job-1", "awaiting_clarification"),
    pushed("turn-2", "job-2", "running"),
  );
  expect(page.reads(), "the first move's read, still out").toBe(2);
  page.engine.rows = [
    row("turn-1", "job-1", "awaiting_clarification", "Ship it on Friday?"),
    row("turn-2", "job-2", "running"),
  ];
  await page.release();
  expect(page.reads(), "one read after the one out, for the moves it missed").toBe(3);
  expect(drawn("runs")).toEqual([
    "turn-1 awaiting_clarification Ship it on Friday?",
    "turn-2 running",
  ]);
});

// ONE READ PER TAB, HOWEVER MANY SCREENS DRAW THE BOARD: a tab with a board, a
// seat's page and the attention queue open reads it once at mount and once a
// move, and each draws the same answer.
//
// Mutation: let each reader ask the board for itself, and the three readers'
// reads pass the case's two at mount.
test("several readers of the board cost one read a move", async () => {
  const page = await mount(
    2,
    <>
      <Runs name="board" />
      <Runs name="seat" />
      <Waiting />
    </>,
    { rows: [row("turn-1", "job-1", "running")], live: [pushed("turn-1", "job-1", "running")] },
  );
  page.engine.rows = [row("turn-1", "job-1", "awaiting_clarification", "Ship it on Friday?")];
  await page.push(pushed("turn-1", "job-1", "awaiting_clarification"));
  expect(page.reads()).toBe(2);
  expect(drawn("board")).toEqual(["turn-1 awaiting_clarification Ship it on Friday?"]);
  expect(drawn("seat")).toEqual(drawn("board"));
  expect(screen.getByLabelText("waiting").textContent).toBe("turn-1");
});

// A PUSH THAT GOES ON DISAGREEING WITH THE ROW ASKS NOTHING MORE. The record
// can lag the push; one read answers the move whatever it finds, and the next
// read is the next move's or the poll's.
//
// Mutation: ask while the push and the row disagree, or on every render, and
// the reads pass the case's two.
test("a push the row still disagrees with after its read asks nothing more", async () => {
  const page = await mount(2, <Runs name="runs" />, {
    rows: [row("turn-1", "job-1", "running")],
    live: [pushed("turn-1", "job-1", "running")],
  });
  await page.push(pushed("turn-1", "job-1", "awaiting_clarification"));
  expect(drawn("runs")).toEqual(["turn-1 running"]);
  page.rerender(<Runs name="runs again" />);
  await page.push(pushed("turn-1", "job-1", "awaiting_clarification"));
  expect(page.reads(), "one read at mount and one for the move").toBe(2);
});

// A HELD RUN'S QUESTION PUT IS A MOVE, though its status stays running
// (ADR-0213): the board is read again at once and the run says it asks. A run
// the record has not caught up with asks off the push alone.
//
// Mutations: key a move on the launch and status alone, and the put asks
// nothing; drop question_waits from a pushed run's row, and the new one does
// not ask.
test("a held run's question put is a move, and a pushed run asks before its row does", async () => {
  const held = (turn: string, launch: string): ExecutorEntry => ({
    ...pushed(turn, launch, "running"),
    question_waits: true,
  });
  const page = await mount(3, <Asking />, {
    rows: [row("turn-1", "job-1", "running")],
    live: [pushed("turn-1", "job-1", "running")],
  });
  expect(screen.getByLabelText("asking").textContent).toBe("");
  page.engine.rows = [{ ...row("turn-1", "job-1", "running"), question_waits: true }];
  await page.push(held("turn-1", "job-1"));
  expect(screen.getByLabelText("asking").textContent).toBe("turn-1");
  expect(page.reads(), "one read at mount and one for the put").toBe(2);
  await page.push(held("turn-1", "job-1"), held("turn-2", "job-2"));
  expect(screen.getByLabelText("asking").textContent).toBe("turn-1 turn-2");
  expect(page.reads(), "a run coming").toBe(3);
});
