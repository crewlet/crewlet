/**
 * The live view's chained poll, against a scripted socket: when a failed read
 * is asked again. A read the node could not answer yet waits the wait its
 * frame named in place of the poll's three seconds, a zero stops the poll,
 * and a read nobody answered keeps it.
 */

import { act, cleanup, render } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { ClientContext } from "./store-hooks.ts";
import { useLiveTail } from "./useLiveTail.ts";
import { EXECUTOR_TAIL_POLL_MS } from "~/contract/executor.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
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

function Probe() {
  const { error } = useLiveTail("turn-1", "job-1");
  return <span data-testid="probe">{error ?? "reading"}</span>;
}

/** Mounts a view over a socket answering each ask with the next of `answers`, the last repeating. */
function mount(answers: Array<() => Promise<unknown>>) {
  const store = new Store();
  const socket = new LiveSocket(store);
  let next = 0;
  const asked = vi.fn(() => answers[Math.min(next++, answers.length - 1)]!());
  (socket as unknown as { query: () => Promise<unknown> }).query = asked;
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Probe />
    </ClientContext.Provider>,
  );
  return asked;
}

/** The node's `unavailable`, naming `retryAfter` seconds as its frame does. */
const notYet = (retryAfter: number) => () =>
  Promise.reject(new QueryError("unavailable", { code: null, detail: null, retryAfter }));

/** A tail that has nothing new yet. */
const quiet = () =>
  Promise.resolve({ outcome: "launching", turn_id: "turn-1", launch_id: "job-1" });

/** Moves the clock and lets what it wakes settle. */
async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

// THE NODE SAID WHEN, and its wait replaces the poll's next tick: a node that
// said seven seconds was asked at three. Mutation: take the sooner of the
// poll and the wait, and the second ask lands at three seconds.
test("a read the node could not answer yet is asked again after the wait it named", async () => {
  const asked = mount([notYet(7), quiet]);
  await afterMicrotasks();
  expect(asked).toHaveBeenCalledTimes(1);
  await advance(7_000 - 1);
  expect(asked).toHaveBeenCalledTimes(1);
  await advance(1);
  expect(asked).toHaveBeenCalledTimes(2);
  // ANSWERED, the poll keeps its own cadence again.
  await advance(EXECUTOR_TAIL_POLL_MS);
  expect(asked).toHaveBeenCalledTimes(3);
});

// A ZERO IS NO WAIT AT ALL: a sandbox setup somebody has to fix, answered the
// same at every ask. Mutation: keep the poll on a zero and it asks again.
test("a read the node says no wait will answer stops the poll", async () => {
  const asked = mount([notYet(0), quiet]);
  await afterMicrotasks();
  await advance(60_000);
  expect(asked).toHaveBeenCalledTimes(1);
});

// ONE NOBODY ANSWERED keeps the poll: the socket's own deadline says nothing
// of the node. Mutation: stop on it and the second ask never goes.
test("a read nobody answered is asked again on the poll", async () => {
  const asked = mount([() => Promise.reject(new QueryError("timeout")), quiet]);
  await afterMicrotasks();
  await advance(EXECUTOR_TAIL_POLL_MS);
  expect(asked).toHaveBeenCalledTimes(2);
});
