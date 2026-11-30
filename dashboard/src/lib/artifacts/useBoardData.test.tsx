/**
 * When a board's dataset is read again after the engine refused it: on the
 * wait its `503` named, never sooner by the dataset's own interval, and not on
 * the interval at all where it named none, until a read answers again.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { useBoardData } from "./useBoardData.ts";
import { ROWS_UNREAD } from "./dashboard.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

/** The one dataset, read on an interval of a minute, the least a board may ask. */
const RATE = {
  id: "rate",
  title: "Error rate",
  source: "engine",
  shape: { columns: [{ key: "rate", type: "number" }] },
  freshness: { mode: "interval", every_seconds: 60 },
};

const BOARD = {
  artifact: "a1",
  version: 1,
  board: { params: [], widgets: [] },
  datasets: [RATE],
  outline: { widgets: [], stats: [], datasets: [] },
};

/** How each read of the dataset is answered, by its number (0 for the first). */
let answer: (n: number) => Response;
let reads: number;

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
  reads = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      if (path.endsWith("/dashboard")) return engineJson(BOARD, 200);
      return answer(reads++);
    }),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

const rows = () =>
  engineJson(
    {
      artifact: "a1",
      version: 1,
      dataset: "rate",
      status: "ready",
      as_of: "2026-11-30T10:00:00Z",
      table: { columns: RATE.shape.columns, rows: [{ rate: 0.02 }] },
    },
    200,
  );

/** The engine's `503`, naming a wait in whole seconds or none. */
const refused = (retryAfter: number | null) =>
  engineJson(
    { error: "unavailable", detail: "this node is behind" },
    503,
    retryAfter === null ? {} : { "Retry-After": String(retryAfter) },
  );

async function advance(ms: number): Promise<void> {
  await act(() => vi.advanceTimersByTimeAsync(ms));
  await afterMicrotasks();
}

function mount() {
  const store = new Store();
  const client = { store, socket: new LiveSocket(store) };
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(ClientContext.Provider, { value: client }, children);
  const view = renderHook(() => useBoardData("a1", 1, null), { wrapper });
  return { view, state: () => view.result.current.datasets.get("rate") };
}

// THE NODE SAID WHEN: a read its `503` named five seconds for is asked again
// then, keeping what is drawn, where it waited for the next interval or the
// reader. Mutation: read it as any failure and nothing asks until the minute.
test("a dataset refused with a wait is read again when the engine said", async () => {
  answer = (n) => (n === 0 ? refused(5) : rows());
  const { state } = mount();
  await afterMicrotasks();
  expect(reads).toBe(1);
  expect(state()?.failure).toBeNull();
  await advance(5_000 - 1);
  expect(reads).toBe(1);
  await advance(1);
  expect(reads).toBe(2);
  expect(state()?.answer?.status).toBe("ready");
});

// A GATEWAY'S 429 NAMING THE CODE IS NO BUDGET OF THE ENGINE'S that refills
// ([RestError.unanswered]): the dataset is said unread rather than held and
// asked again on the gateway's word, and the CONTROL, the engine's, is asked
// again after its wait. Mutation: read the code without the mark, and the
// gateway's 429 is asked again in three seconds.
test("only the engine's 429 naming the read budget is asked again when it refills", async () => {
  for (const [what, budget, asked] of [
    [
      "a gateway's",
      new Response(JSON.stringify({ error: "read_budget" }), {
        status: 429,
        headers: { "Retry-After": "3" },
      }),
      1,
    ],
    ["the engine's", engineJson({ error: "read_budget" }, 429, { "Retry-After": "3" }), 2],
  ] as const) {
    reads = 0;
    answer = (n) => (n === 0 ? budget : rows());
    const { view, state } = mount();
    await afterMicrotasks();
    await advance(3_000);
    expect(reads, what).toBe(asked);
    expect(state()?.failure !== null, what).toBe(asked === 1);
    view.unmount();
  }
});

// AN INTERVAL NEVER ASKS INSIDE THE ENGINE'S WAIT: the reader's refresh at
// fifty seconds is refused for twenty, across the interval's tick at sixty.
// Mutation: let the interval through and it asks at sixty.
test("an interval does not ask a dataset inside a wait the engine named", async () => {
  answer = (n) => (n === 1 ? refused(20) : rows());
  const { view } = mount();
  await afterMicrotasks();
  await advance(50_000);
  act(() => view.result.current.refresh(["rate"]));
  await afterMicrotasks();
  expect(reads).toBe(2);
  await advance(10_000);
  expect(reads).toBe(2);
  await advance(10_000);
  expect(reads).toBe(3);
});

// NO WAIT NAMED IS NO WAIT TO SIT OUT: a `503` naming none leaves the
// dataset's interval, said as a read that failed, until a read answers it
// again; then the interval asks as before. Mutation: keep the interval on it.
test("a dataset refused with no wait leaves its interval until a read answers", async () => {
  answer = (n) => (n === 0 ? refused(null) : rows());
  const { view, state } = mount();
  await afterMicrotasks();
  expect(state()?.failure).toBe(ROWS_UNREAD);
  await advance(3 * 60_000);
  expect(reads).toBe(1);
  act(() => view.result.current.refresh(["rate"]));
  await afterMicrotasks();
  expect(reads).toBe(2);
  expect(state()?.failure).toBeNull();
  await advance(60_000);
  expect(reads).toBe(3);
});
