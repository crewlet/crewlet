/**
 * An `unavailable` answer is asked again without anybody reloading — after
 * the wait the ENGINE named.
 *
 * The engine answers `unavailable` for a question it will be able to answer in
 * a moment: a projection catching up after a restart, or a coordination store
 * that did not respond. The banner for it tells a person the screen fills in
 * on its own, and for every query without a poll that was untrue, because
 * nothing asked again. The wait is the frame's `retry_after_seconds` — this
 * node's own lag over its drain rate — and never a constant of the client's.
 */

import { act, cleanup, render } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { ClientContext } from "./store-hooks.ts";
import { useQuery } from "./useQuery.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
import { UNAVAILABLE_RETRY_MS } from "~/contract/retry.ts";
import { afterMicrotasks } from "~/test/settle.ts";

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
  vi.useFakeTimers();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

function Probe({ pollMs }: { pollMs?: number }) {
  const { data, error } = useQuery("fleet", undefined, { pollMs });
  return <span data-testid="probe">{error ?? (data ? "answered" : "waiting")}</span>;
}

/** Mounts a probe over a socket whose answers are scripted, one per ask. */
function mount(answers: Array<() => Promise<unknown>>, pollMs?: number) {
  const store = new Store();
  const socket = new LiveSocket(store);
  // One answer per ask, the last one repeating: a test that wants two asks
  // scripts two, and a test that wants one refusal for ever scripts one.
  let next = 0;
  const asked = vi.fn(() => answers[Math.min(next++, answers.length - 1)]!());
  (socket as unknown as { query: () => Promise<unknown> }).query = asked;
  const view = render(
    <ClientContext.Provider value={{ store, socket }}>
      <Probe pollMs={pollMs} />
    </ClientContext.Provider>,
  );
  return { asked, text: () => view.getByTestId("probe").textContent };
}

/**
 * A refusal with the code, and for `unavailable` the wait its frame named —
 * as the socket builds it (`refusalOf`): the state log's refusal, whose
 * `retryAfter` is the hint.
 */
const refuse =
  (code: string, hint: number | null = null) =>
  () =>
    Promise.reject(
      new QueryError(code, hint === null ? null : { code: null, detail: null, retryAfter: hint }),
    );
const answer = () => Promise.resolve({ nodes: [] });

test("an unavailable answer is asked again after the engine's wait, and fills in", async () => {
  const { asked, text } = mount([refuse("unavailable", 3), answer]);
  await afterMicrotasks();
  expect(text()).toBe("unavailable");
  expect(asked).toHaveBeenCalledTimes(1);

  // NOT BEFORE: a node that said three seconds asked sooner is a node asked
  // again before anything could have changed.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(2_999);
  });
  expect(asked).toHaveBeenCalledTimes(1);

  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  expect(asked).toHaveBeenCalledTimes(2);
  expect(text()).toBe("answered");
});

// A LONGER WAIT IS HONOURED TOO: a node grinding through a long backlog that
// asks for twelve seconds is not asked at five.
test("a long hint is waited out", async () => {
  const { asked } = mount([refuse("unavailable", 12), answer]);
  await afterMicrotasks();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(11_000);
  });
  expect(asked).toHaveBeenCalledTimes(1);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1_000);
  });
  expect(asked).toHaveBeenCalledTimes(2);
});

// A slow poll does not hold a recovering screen for its whole interval.
test("an unavailable answer comes back sooner than a slow poll would", async () => {
  const { asked } = mount([refuse("unavailable", 5), answer], 60_000);
  await afterMicrotasks();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5_000);
  });
  expect(asked).toHaveBeenCalledTimes(2);
});

// NOR SOONER THAN THE ENGINE SAID BY A FAST ONE: a node that said twelve
// seconds is not asked at three, six and nine. Mutation: take the sooner of
// the poll and the hint and the second ask lands at three seconds.
test("an unavailable answer is not asked again sooner by a fast poll", async () => {
  const { asked } = mount([refuse("unavailable", 12), answer], 3_000);
  await afterMicrotasks();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(11_999);
  });
  expect(asked).toHaveBeenCalledTimes(1);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  expect(asked).toHaveBeenCalledTimes(2);
  // ANSWERED, the poll keeps its own cadence again.
  await act(async () => {
    await vi.advanceTimersByTimeAsync(3_000);
  });
  expect(asked).toHaveBeenCalledTimes(3);
});

// A ZERO HINT IS THE ENGINE SAYING WAITING WILL NOT CHANGE IT — a full log, a
// record this node cannot decode — so nothing re-asks on a timer, the poll
// included; a reconnect or the reader does. Mutation: fall back to the poll
// on a zero and the poll asks every five seconds.
test.each([undefined, 5_000])(
  "a zero hint is not asked again on its own (poll %s)",
  async (poll) => {
    const { asked } = mount([refuse("unavailable", 0), answer], poll);
    await afterMicrotasks();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(asked).toHaveBeenCalledTimes(1);
  },
);

// AN UNAVAILABLE FRAME THAT NAMED NO WAIT is a peer that said nothing better,
// and waits what the engine says when it has nothing better.
test("an unavailable answer that named no wait is asked again after the default", async () => {
  const { asked } = mount([refuse("unavailable"), answer]);
  await afterMicrotasks();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(UNAVAILABLE_RETRY_MS - 1);
  });
  expect(asked).toHaveBeenCalledTimes(1);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  expect(asked).toHaveBeenCalledTimes(2);
});

// A REFUSAL NAMING NO WAIT keeps the poll's cadence: it is a fact about the
// request or the reader, which a poll asks about again as it would have.
// Mutation: stop the poll on every refusal and the second ask never goes.
test("a refusal that names no wait keeps the poll's cadence", async () => {
  const { asked } = mount([refuse("unauthorized"), answer], 5_000);
  await afterMicrotasks();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(5_000);
  });
  expect(asked).toHaveBeenCalledTimes(2);
});

// Only `unavailable` is asked again on its own. Any other code is a fact
// about the request or the reader that waiting does not change.
test.each([
  ["bad_params", null],
  ["unknown_query", null],
  ["query_failed", null],
  ["unauthorized", null],
] as const)("a %s answer is not asked again", async (code, hint) => {
  const { asked } = mount([refuse(code, hint)]);
  await afterMicrotasks();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(120_000);
  });
  expect(asked).toHaveBeenCalledTimes(1);
});

// THE SENTENCE IS THE ANSWER'S, AND ONLY WHILE IT STANDS. A `bad_params`
// refusal's detail reaches the screen beside its code; an answer that follows
// clears it, so a window the reader fixed is never captioned with the refusal
// of the one before.
test("a refusal's sentence is on the result until an answer replaces it", async () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  let next = 0;
  (socket as unknown as { query: () => Promise<unknown> }).query = () =>
    next++ === 0
      ? Promise.reject(new QueryError("bad_params", null, "days=91 is too many"))
      : Promise.resolve({ nodes: [] });
  function Said() {
    const { error, detail, refetch } = useQuery("fleet");
    return (
      <button type="button" onClick={refetch} data-testid="said">
        {error ?? "ok"}|{detail ?? ""}
      </button>
    );
  }
  const view = render(
    <ClientContext.Provider value={{ store, socket }}>
      <Said />
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
  expect(view.getByTestId("said").textContent).toBe("bad_params|days=91 is too many");
  await act(async () => {
    view.getByTestId("said").click();
  });
  expect(view.getByTestId("said").textContent).toBe("ok|");
});

// WHAT A REFUSAL DOES TO THE READING ON SCREEN turns on what it says. A failure
// to answer keeps the last reading beside it; an answer about the subject (it
// is gone, or no longer this reader's) replaces it. Kept, a task deleted for
// good was drawn whole, Restore included, under its own "No task called" state.
// Mutation: keep `prev.data` on every refusal and the not_found rows go red.
test.each([
  ["not_found", "replaced"],
  ["unauthorized", "replaced"],
  ["artifact_trashed", "replaced"],
  ["unavailable", "kept"],
  ["timeout", "kept"],
  ["closed", "kept"],
  ["query_failed", "kept"],
] as const)("%s after a reading leaves it %s", async (code, outcome) => {
  const store = new Store();
  const socket = new LiveSocket(store);
  let next = 0;
  (socket as unknown as { query: () => Promise<unknown> }).query = () =>
    next++ === 0 ? Promise.resolve({ nodes: [] }) : Promise.reject(new QueryError(code, null));
  function Reading() {
    const { data, error, refetch } = useQuery("fleet");
    return (
      <button type="button" onClick={refetch} data-testid="reading">
        {error ?? "ok"}|{data ? "data" : "none"}
      </button>
    );
  }
  const view = render(
    <ClientContext.Provider value={{ store, socket }}>
      <Reading />
    </ClientContext.Provider>,
  );
  await afterMicrotasks();
  expect(view.getByTestId("reading").textContent).toBe("ok|data");
  await act(async () => {
    view.getByTestId("reading").click();
  });
  expect(view.getByTestId("reading").textContent).toBe(
    `${code}|${outcome === "kept" ? "data" : "none"}`,
  );
});

// A READING THAT WAS KEPT SAYS WHOSE IT IS. Asked for one person's rows and refused, the hook still
// holds everybody's, and a screen that drew them would show them under that person's name. The same
// question refused after its own answer is no such case: that reading is only old.
// Mutation: go by the error alone, or leave out what the last answer was of.
test("a reading kept from another question says so, until this one is answered", async () => {
  const store = new Store();
  const socket = new LiveSocket(store);
  const scripted: Array<() => Promise<unknown>> = [];
  (socket as unknown as { query: () => Promise<unknown> }).query = () => scripted.shift()!();
  let ask: () => void = () => {};
  function Reading({ of }: { of: string }) {
    const { data, error, ofLastQuestion, refetch } = useQuery("activity", { seat: of });
    ask = refetch;
    return (
      <span data-testid="reading">
        {error ?? "ok"}|{data ? "data" : "none"}|{ofLastQuestion ? "another's" : "its own"}
      </span>
    );
  }
  const over = (of: string) => (
    <ClientContext.Provider value={{ store, socket }}>
      <Reading of={of} />
    </ClientContext.Provider>
  );
  const reading = () => view.getByTestId("reading").textContent;
  scripted.push(answer, refuse("timeout"), refuse("bad_params"), answer);

  const view = render(over("maya"));
  expect(reading()).toBe("ok|none|its own");
  await afterMicrotasks();
  expect(reading()).toBe("ok|data|its own");
  await act(async () => ask());
  expect(reading()).toBe("timeout|data|its own");

  view.rerender(over("theo"));
  expect(reading()).toBe("ok|data|another's");
  await afterMicrotasks();
  expect(reading()).toBe("bad_params|data|another's");
  await act(async () => ask());
  expect(reading()).toBe("ok|data|its own");
});
