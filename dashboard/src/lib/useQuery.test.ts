/**
 * When a query asks the engine again.
 *
 * The interval is for answers that drift on their own. It is the wrong tool
 * for an answer a person changes SOMEWHERE ELSE — setting an integration up
 * means leaving for the third-party app, doing something there, and coming
 * back — and coming back is a stronger signal than any cadence can be.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import { useQuery, type QueryResult } from "./useQuery.ts";
import { retryFailedReads } from "./failedReads.ts";
import { TRANSCRIPT_QUERY_TIMEOUT_MS } from "~/contract/wire.ts";
import { useClient, useConnection } from "./store-hooks.ts";
import { eventually, settled } from "~/test/settle.ts";
import { QueryError, type LogRefusal } from "~/protocol/index.ts";
import { APPLIED_REVISION, session } from "~/protocol/session.ts";

vi.mock("./store-hooks.ts", () => ({
  useClient: vi.fn(),
  useConnection: vi.fn(),
}));

/**
 * visible drives the tab between hidden and visible, as a browser does —
 * INSIDE `act`, so everything the event causes (a refetch, the render it
 * schedules, the effect that asks) has happened when it returns, and a case
 * that asserts nothing was asked asserts it of a hook that has finished.
 */
function visible(is: boolean) {
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => (is ? "visible" : "hidden"),
  });
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
}

/** asked counts the queries one render made, and answers them all. */
function asked() {
  const query = vi.fn().mockResolvedValue({});
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  return query;
}

afterEach(() => {
  // EXPLICIT, because this tree does not configure auto-cleanup: a hook left
  // mounted keeps its visibilitychange listener, so the next test's toggle
  // fires every earlier test's query too. Written the wrong way first, and
  // the counts it produced looked exactly like the feature misbehaving.
  cleanup();
  vi.restoreAllMocks();
  visible(true);
});

// A TAB COMING BACK ASKS AGAIN.
//
// Measured without it: a GitHub App installed in about eight seconds, then a
// card still asking for the install, because the screen held what it had read
// before the operator left and its poll was a minute away.
test("a query that watches focus re-asks when the tab comes back", async () => {
  const query = asked();
  renderHook(() => useQuery("integrations", undefined, { refetchOnFocus: true }));
  await eventually(() => expect(query).toHaveBeenCalledTimes(1));

  visible(false);
  visible(true);
  await eventually(() => expect(query).toHaveBeenCalledTimes(2));
});

// AND A HIDDEN TAB DOES NOT.
//
// The event fires in both directions and only one of them is a person
// arriving to read the answer.
test("going away does not ask", async () => {
  const query = asked();
  renderHook(() => useQuery("integrations", undefined, { refetchOnFocus: true }));
  await eventually(() => expect(query).toHaveBeenCalledTimes(1));

  visible(false);
  await settled(() => query.mock.calls.length);
  expect(query).toHaveBeenCalledTimes(1);
});

// AND A QUERY THAT DID NOT ASK FOR IT IS UNTOUCHED.
//
// Default off, because most answers are not changed from outside the screen
// and a tab switch is not a reason to re-ask every one of them.
test("focus is opt-in", async () => {
  const query = asked();
  renderHook(() => useQuery("integrations"));
  await eventually(() => expect(query).toHaveBeenCalledTimes(1));

  visible(false);
  visible(true);
  await settled(() => query.mock.calls.length);
  expect(query).toHaveBeenCalledTimes(1);
});

// A WRITE FROM THIS TAB IS READ BACK AT ITS POSITION — every question that
// takes a floor names it from then on, a poll included, because a poll that
// came round a second after the write on a node that had not applied it would
// redraw the row as it was before the press.
test("a question that takes a floor names this tab's, and a caller's own freshness wins", async () => {
  const { withFloor } = await import("./useQuery.ts");
  const { session } = await import("~/protocol/session.ts");
  session.written("pages", "CREWLET_PAGES_LOG@1:77", []);
  expect(withFloor("page", JSON.stringify({ id: "p1" }))).toEqual({
    id: "p1",
    read_level: "session",
    min_position: ["CREWLET_PAGES_LOG@1:77"],
  });
  // A question with no floor to take is sent as it was asked.
  expect(withFloor("viewer", "{}")).toEqual({});
  // A caller that named its own freshness asked for something specific, and
  // a staleness bound beside `session` is a request the engine refuses.
  expect(withFloor("page", JSON.stringify({ id: "p1", max_lag_seq: 5 }))).toEqual({
    id: "p1",
    max_lag_seq: 5,
  });
});

test("a write from this tab asks the questions it moved again, and no others", async () => {
  const { session } = await import("~/protocol/session.ts");
  const query = asked();
  renderHook(() => useQuery("work_items", {}));
  renderHook(() => useQuery("pages", {}));
  await eventually(() => expect(query).toHaveBeenCalledTimes(2));
  act(() => session.written("tracker", "CREWLET_TRACKER_LOG@1:5", []));
  await settled(() => query.mock.calls.length);
  expect(query).toHaveBeenCalledTimes(3);
  expect(query.mock.calls[2]?.slice(0, 2)).toEqual([
    "work_items",
    { read_level: "session", min_position: ["CREWLET_TRACKER_LOG@1:5"] },
  ]);
});

// A QUESTION JUST ENABLED IS LOADING FROM ITS FIRST RENDER, before its effect
// has sent it. A read gated on the viewer's answer turns on in a render whose
// state still says it was off, and every render of that frame read "not
// loading, no data" — which a screen draws as answered with nothing. The
// CONTROL is the same question still disabled, which is not loading.
// Mutation: return the effect's state as it stands and the first render after
// enabling reads `loading: false`.
test("a question just enabled is loading before it is sent", () => {
  asked();
  const seen: boolean[] = [];
  const { rerender } = renderHook(
    ({ on }: { on: boolean }) => {
      const result = useQuery("integrations", undefined, { enabled: on });
      seen.push(result.loading);
      return result;
    },
    { initialProps: { on: false } },
  );
  expect(seen.at(-1)).toBe(false);
  const before = seen.length;
  rerender({ on: true });
  expect(seen[before]).toBe(true);
});

// AND AN ANSWER OF NULL IS AN ANSWER: the company document is null where no
// company is active, and a question that answered it is not still loading —
// read off "no data" instead, a node with no company drew a skeleton for ever.
// Mutation: decide "not yet sent" from the data and this never settles.
test("a question answered null is not loading", async () => {
  const query = vi.fn().mockResolvedValue(null);
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  const { result } = renderHook(() => useQuery("config"));
  expect(result.current.loading).toBe(true);
  await eventually(() => expect(result.current.loading).toBe(false));
  expect(result.current.data).toBeNull();
});

// A QUESTION'S WAIT AND ITS END GO TO THE SOCKET: the wait a screen names is
// the one the socket sends (`wait_ms`), a question naming none waits the
// socket's own, and a question the hook stops waiting for (unmounted, or asked
// again) is given up on through its signal, which the socket sends on as
// `query_cancel`, so the engine stops reading for nobody.
// Mutation: drop the wait, or the signal, and a transcript page waits ten
// seconds, or its abandoned read runs on for minutes.
test("a question's wait reaches the socket, and its signal ends with the question", async () => {
  const query = vi.fn((..._: unknown[]) => new Promise(() => undefined));
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  const named = renderHook(() =>
    useQuery("executor_session", { turn_id: "t" }, { waitMs: TRANSCRIPT_QUERY_TIMEOUT_MS }),
  );
  renderHook(() => useQuery("fleet"));
  await eventually(() => expect(query).toHaveBeenCalledTimes(2));
  const call = (what: string) => query.mock.calls.find((args) => args[0] === what) ?? [];
  expect(call("executor_session")[2]).toBe(TRANSCRIPT_QUERY_TIMEOUT_MS);
  expect(call("fleet")[2]).toBeUndefined();
  const signal = call("executor_session")[3] as AbortSignal;
  expect(signal.aborted).toBe(false);
  named.unmount();
  expect(signal.aborted).toBe(true);
  expect((call("fleet")[3] as AbortSignal).aborted).toBe(false);
});

// A REVISION THIS NODE APPLIED asks again what a reconnect asks again: a read
// that opted out of reconnects (a transcript, a code search) is not moved by one.
test("a revision this node applied asks again every read that a reconnect would, and no other", async () => {
  const query = asked();
  renderHook(() => useQuery("limits"));
  renderHook(() => useQuery("settings", undefined, { refetchOnReconnect: false }));
  await settled();
  const count = (what: string) => query.mock.calls.filter((c) => c[0] === what).length;
  expect([count("limits"), count("settings")]).toEqual([1, 1]);
  act(() => {
    session.written(null, null, [APPLIED_REVISION]);
  });
  await eventually(() => expect(count("limits")).toBe(2));
  expect(count("settings")).toBe(1);
});

/** An ask the case answers or refuses when it chooses. */
interface HeldAsk {
  params: Record<string, unknown>;
  answer: (data: unknown) => void;
  refuse: (err: unknown) => void;
}

/** A socket whose every ask waits for the case: each lands in the list. */
function heldAsks(): HeldAsk[] {
  const asks: HeldAsk[] = [];
  const query = vi.fn(
    (_what: string, params: Record<string, unknown>) =>
      new Promise((answer, refuse) => {
        asks.push({ params, answer, refuse });
      }),
  );
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  return asks;
}

/** A turn read whose turn the case moves, and every result it rendered. */
function turnRead(asks: HeldAsk[]) {
  const seen: QueryResult<unknown>[] = [];
  const hook = renderHook(
    ({ turn }: { turn: string }) => {
      const read = useQuery("turn", { turn_id: turn });
      seen.push(read);
      return read;
    },
    { initialProps: { turn: "A" } },
  );
  /** Name another turn, and let its ask go out; the results rendered since. */
  const move = async (turn: string) => {
    const from = seen.length;
    hook.rerender({ turn });
    await settled(() => asks.length);
    return seen.slice(from).map(({ error, refusal, detail, loading }) => ({
      error,
      refusal,
      detail,
      loading,
    }));
  };
  return { result: hook.result, move };
}

/** What a result says of a refusal. */
function refused({ error, refusal, detail }: QueryResult<unknown>) {
  return { error, refusal, detail };
}

// A REFUSAL IS ITS QUESTION'S. Once the parameters name another question, the
// refusal of the one before is not reported, from the render that names it,
// until the new question answers: kept, a screen moved to another object drew
// the first one's refusal under the second's name. The new question's own
// refusal is reported when it comes. The same question asked again is not a
// new one: its refusal stands while it is asked, and its failure to answer
// keeps the last good answer beside it.
// Mutations: keep a refusal across a change of parameters, or drop it only
// once the effect has caught up, and the renders naming B carry A's; drop it
// on every ask, and the same question asked again loses its own.
test("a refusal is reported only for its question: none once the parameters name another, until that one answers", async () => {
  const asks = heldAsks();
  const { result, move } = turnRead(asks);
  await settled(() => asks.length);
  const full: LogRefusal = { code: "log_full", detail: "The state log is full.", retryAfter: 0 };
  await act(async () => asks[0]!.refuse(new QueryError("unavailable", full)));
  expect(refused(result.current)).toEqual({ error: "unavailable", refusal: full });

  const naming = { error: null, refusal: null, detail: undefined, loading: true };
  const namingB = await move("B");
  expect(asks.map((a) => a.params.turn_id)).toEqual(["A", "B"]);
  expect(namingB, "a render naming B before it answered").toEqual(namingB.map(() => naming));
  const sentence = "turn_id must be a UUID.";
  await act(async () => asks[1]!.refuse(new QueryError("bad_params", null, sentence)));
  expect(refused(result.current)).toEqual({ error: "bad_params", refusal: null, detail: sentence });

  const namingC = await move("C");
  expect(namingC, "a render naming C before it answered").toEqual(namingC.map(() => naming));
  const answer = { events: [] };
  await act(async () => asks[2]!.answer(answer));
  act(() => result.current.refetch());
  await settled(() => asks.length);
  await act(async () => asks[3]!.refuse(new QueryError("timeout")));
  expect([result.current.data, result.current.error]).toEqual([answer, "timeout"]);
  act(() => result.current.refetch());
  await settled(() => asks.length);
  expect(asks.map((a) => a.params.turn_id)).toEqual(["A", "B", "C", "C", "C"]);
  expect([result.current.data, result.current.error], "C asked again").toEqual([answer, "timeout"]);
});

// TRY AGAIN ASKS A READ AGAIN ONLY WHILE ITS OWN QUESTION FAILED. A read whose
// parameters moved on from a refused question leaves the set the banner's Try
// again asks until its new question is refused: held there by the refusal
// before, a press re-sent the new question while it was still in flight.
// Mutation: hold the read in the set on any refusal it holds, whatever
// question it answered, and the press sends B a second time.
test("Try again asks a read again only while its own question failed", async () => {
  const asks = heldAsks();
  const { move } = turnRead(asks);
  const turns = () => asks.map((a) => a.params.turn_id);
  const press = async () => {
    act(() => retryFailedReads());
    await settled(() => asks.length);
  };
  await settled(() => asks.length);
  await act(async () => asks[0]!.refuse(new QueryError("timeout")));
  await press();
  expect(turns(), "A failed, and the press asks it again").toEqual(["A", "A"]);
  await move("B");
  await press();
  expect(turns(), "B asked while still in flight").toEqual(["A", "A", "B"]);
  await act(async () => asks[2]!.refuse(new QueryError("timeout")));
  await press();
  expect(turns()).toEqual(["A", "A", "B", "B"]);
});

// WHAT A SCREEN SAVED IS DRAWN UNTIL AN ASK SENT AFTER IT IS ANSWERED, and no
// longer, whatever that answer holds: a broker put back from an older copy of
// its store goes on below the revisions it gave before. An ask out as the save
// landed was sent before it, and its answer is drawn at no moment.
//
// Mutations: give up the ask out only as the next one goes, and its answer is
// drawn over the save; send none, and the save stands for ever.
test("what a screen saved is drawn until an ask sent after it is answered", async () => {
  const asks = heldAsks();
  const { result } = renderHook(() => useQuery("home_board"));
  const board = (revision: number) => ({ seat: "pm", board: null, revision });
  await settled(() => asks.length);
  await act(async () => asks[0]!.answer(board(7)));
  act(() => result.current.refetch());
  await settled(() => asks.length);
  expect(asks).toHaveLength(2);
  await act(async () => {
    result.current.saved(board(8));
    asks[1]!.answer(board(7));
  });
  expect(result.current.data).toEqual(board(8));
  await settled(() => asks.length);
  expect(asks).toHaveLength(3);
  await act(async () => asks[2]!.answer(board(3)));
  expect(result.current.data).toEqual(board(3));
  // THE WRITE BEHIND A SAVE ASKS AGAIN AS WELL: one ask answers both.
  await act(async () => {
    session.written(null, null, ["home_board"]);
    result.current.saved(board(4));
  });
  await settled(() => asks.length);
  expect(asks).toHaveLength(4);
});

// AN ASK SENT IN THE COMMIT THAT BRINGS A MOVE ANSWERS IT: a question enabled
// together with a move is asked once, not once and again for the move, and a
// later move asks once more. The newest move is taken before the commit's
// effects send anything (`refetchOnMove`).
//
// Mutation: take the newest move in a passive effect declared after the one
// that asks, and the first answer is followed by a second ask for a move it
// already held.
test("a question enabled with a move is asked once, and a later move once more", async () => {
  const query = asked();
  const { rerender } = renderHook(
    ({ on, move }: { on: boolean; move: string }) =>
      useQuery("executors", undefined, { enabled: on, refetchOnMove: move }),
    { initialProps: { on: false, move: "m1" } },
  );
  rerender({ on: true, move: "m2" });
  await settled(() => query.mock.calls.length);
  expect(query).toHaveBeenCalledTimes(1);
  rerender({ on: true, move: "m2" });
  await settled(() => query.mock.calls.length);
  expect(query, "a redraw saying the same move").toHaveBeenCalledTimes(1);
  rerender({ on: true, move: "m3" });
  await settled(() => query.mock.calls.length);
  expect(query).toHaveBeenCalledTimes(2);
});

// A VALUE THAT MOVES AND MOVES BACK WHILE AN ASK IS OUT HAS STILL MOVED: the ask
// out may have read the record between the two, so one ask after it reads it
// again. A move is counted, never compared with the value an ask was sent after.
//
// Mutation: compare the newest value with the one the ask out was sent after,
// and the record is left as that ask read it.
test("a value that moves and moves back while an ask is out is asked once after it", async () => {
  let answer: (value: unknown) => void = () => undefined;
  const query = vi.fn(() => new Promise((resolve) => (answer = resolve)));
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  const { rerender } = renderHook(
    ({ move }: { move: string }) => useQuery("executors", undefined, { refetchOnMove: move }),
    { initialProps: { move: "m1" } },
  );
  await settled(() => query.mock.calls.length);
  rerender({ move: "m2" });
  rerender({ move: "m1" });
  await settled(() => query.mock.calls.length);
  expect(query, "nothing over the ask out").toHaveBeenCalledTimes(1);
  await act(async () => answer({ runs: [] }));
  await settled(() => query.mock.calls.length);
  expect(query).toHaveBeenCalledTimes(2);
});
