/**
 * The Timeline tab as a screen: what it asks the engine, and what it says.
 *
 * The placement rules are `lib/waterfall.test.ts`'s. What these hold is the
 * part a pure model cannot: that an executor's live output from its box is asked
 * for ONLY while a reader has its span open (and stops the moment they close
 * it), that a silent host is named rather than drawn as an empty tail, and
 * that a person's note is drawn as what became of it.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import type { PhaseRecord } from "~/lib/phases.ts";
import { buildWaterfall } from "~/lib/waterfall.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
import type { EventRecord, ExecutorTailAnswer } from "~/protocol/index.ts";
import { phaseRecord, toolCall } from "~/test/phaseRecord.ts";
import {
  HELD_ARGUMENTS,
  SEALED_ARGUMENTS,
  SEALED_RESULT,
  UNKNOWN_ARGUMENTS,
} from "~/lib/withheld.ts";
import { EXECUTOR_TAIL_POLL_MS } from "~/contract/executor.ts";
import { EMPTY_VIEW } from "~/lib/useLiveTail.ts";
import { Waterfall, holdingLine, liveState, steerMarks } from "./Waterfall.tsx";
import { browserHolds } from "./holds.ts";
import { withDerived } from "~/test/org.ts";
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
  location.hash = "#/live/turns/turn-1";
});

afterEach(() => {
  cleanup();
  // jsdom draws its frames on one timer, and asks for another only once that
  // one has run: left on a clock a case faked, no later case has a frame.
  if (vi.isFakeTimers()) vi.runOnlyPendingTimers();
  vi.useRealTimers();
});

const T0 = Date.parse("2026-09-28T10:00:00Z");
const iso = (ms: number) => new Date(T0 + ms).toISOString();

function event(type: string, ms: number, payload: Record<string, unknown>): EventRecord {
  return {
    id: `${type}-${ms}`,
    type,
    timestamp: iso(ms),
    source: "SWE",
    actor: "SWE",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    payload: { turn_id: "turn-1", ...payload },
  };
}

/** A turn parked on one launch of its executor that is still out. */
const PARKED = [
  event("agent_turn_started", 0, { started_at: iso(0) }),
  event("executor_launched", 1_000, {
    launch_id: "L1",
    started_at: iso(1_000),
    harness: "claude-code",
  }),
];

/** Mount the Timeline over a stubbed tail answer, counting the asks. */
function mount(
  events: EventRecord[],
  tail: ExecutorTailAnswer | Error | ((asked: number) => ExecutorTailAnswer | Error),
  {
    selected: initial = "",
    now = T0 + 60_000,
    org,
    phases = [],
    browser,
  }: {
    selected?: string;
    now?: number;
    org?: Record<string, unknown>;
    phases?: PhaseRecord[];
    /** What `executor_browser` answers, for a launch with a browser. */
    browser?: Record<string, unknown>;
  } = {},
) {
  const store = new Store();
  if (org) store.applyOrg(withDerived(org) as never);
  const socket = new LiveSocket(store);
  const asked: Record<string, unknown>[] = [];
  (socket as unknown as { query: (what: string, p: unknown) => Promise<unknown> }).query = (
    what: string,
    params: unknown,
  ) => {
    if (what === "executor_tail") {
      asked.push(params as Record<string, unknown>);
      // A FUNCTION ANSWERS THE NTH ASK, for a run whose output grows; an
      // ERROR is the engine refusing it.
      const answer = typeof tail === "function" ? tail(asked.length) : tail;
      return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
    }
    if (what === "executor_browser" && browser) return Promise.resolve(browser);
    return Promise.resolve({});
  };
  const model = buildWaterfall({ events, phases, now, running: true, parked: true });
  let selected = initial;
  const draw = () => (
    <ClientContext.Provider value={{ store, socket }}>
      <ViewerProvider>
        <Router>
          <Waterfall
            model={model}
            phases={phases}
            marks={steerMarks(events, "turn-1")}
            holds={browserHolds([])}
            agent="SWE"
            selected={selected}
            onSelect={(id) => {
              selected = id;
              view.rerender(draw());
            }}
            now={now}
            turnId="turn-1"
          />
        </Router>
      </ViewerProvider>
    </ClientContext.Provider>
  );
  const view = render(draw());
  return { asked, selected: () => selected };
}

async function flush() {
  await afterMicrotasks();
}

const RUNNING: ExecutorTailAnswer = {
  outcome: "tail",
  turn_id: "turn-1",
  launch_id: "L1",
  node: "node-b",
  output: {
    text: "running go test ./...",
    source: "transcript",
    cut: false,
    as_of: iso(59_000),
    finished: false,
    behind: 0,
    reset: true,
    epoch: "transcript@0",
    start: 0,
    end: 21,
    digest: "d21",
  },
};

describe("an executor's live output from its box", () => {
  test("is asked for only while its span is open, and no longer once it is closed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false, toFake: ["setTimeout", "clearTimeout"] });
    const { asked } = mount(PARKED, RUNNING);
    await flush();
    // NOBODY IS LOOKING: the launch is drawn, and nothing is asked.
    expect(screen.getByRole("button", { name: /^Launch/ })).toBeTruthy();
    expect(asked).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: /^Launch/ }));
    await flush();
    // HOLDING NOTHING YET, it names no cursor: the host answers what there is.
    expect(asked).toEqual([{ turn_id: "turn-1", launch_id: "L1" }]);
    expect(screen.getByText("running go test ./...")).toBeTruthy();

    // IT POLLS while open…
    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS);
    });
    expect(asked).toHaveLength(2);

    // …AND STOPS WHEN CLOSED.
    fireEvent.click(screen.getByRole("button", { name: "Close the span" }));
    await flush();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS * 3);
    });
    expect(asked).toHaveLength(2);
  });

  test("a silent host is named, never drawn as an empty tail", async () => {
    mount(
      PARKED,
      { outcome: "host_silent", turn_id: "turn-1", launch_id: "L1", node: "node-b" },
      { selected: "run:L1" },
    );
    expect(await screen.findByText("node-b didn’t answer. Retrying.")).toBeTruthy();
    expect(screen.queryByText("No output yet.")).toBeNull();
  });

  // A GONE BOX IS SAID TO BE, and the view keeps asking until the executor's
  // record moves on: the launch is recorded lost and its round carried on in a
  // fresh one, so the notice says what comes next is the record's, not that
  // the executor ended.
  // Drawn as a failed read, a person watching was told the engine had failed.
  test("a gone box is said to be, never drawn as a failed read", async () => {
    mount(
      PARKED,
      { outcome: "box_gone", turn_id: "turn-1", launch_id: "L1", node: "node-b" },
      { selected: "run:L1" },
    );
    expect(
      await screen.findByText(
        "The executor’s box is gone, so no more output will come from this launch. Its record will say what happens next.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText("No output yet.")).toBeNull();
    expect(liveState({ outcome: "box_gone", turn_id: "t", launch_id: "L" }, false)).toBe(
      "The executor's box is gone.",
    );
  });

  // A FAILED READ IS TOLD IN THE ENGINE'S WORDS, never its code: the
  // sentence the engine sends for the condition where it sends one, and the
  // screen's own sentence for the code where it does not. It printed the code
  // ("The executor's output could not be read: unavailable."), which no person can
  // act on.
  //
  // Mutation: print the code again, and every row goes red.
  test("a failed read is told in the engine's words, never by its code", async () => {
    const said = "The coding sandbox didn’t answer. Try again in a moment.";
    for (const [failure, words] of [
      [new QueryError("unavailable", { code: null, detail: said, retryAfter: 5 }), said],
      [
        new QueryError("unavailable", {
          code: null,
          detail:
            "The coding sandbox isn’t set up for this. An administrator needs to fix its setup.",
          retryAfter: 0,
        }),
        "The coding sandbox isn’t set up for this. An administrator needs to fix its setup.",
      ],
      [new QueryError("query_failed"), "This didn’t load: the engine failed to answer."],
    ] as const) {
      mount(PARKED, failure, { selected: "run:L1" });
      expect(await screen.findByText(words)).toBeTruthy();
      for (const code of ["unavailable", "query_failed"]) {
        expect(screen.queryByText(new RegExp(code))).toBeNull();
      }
      cleanup();
    }
  });

  // A READ THAT FAILS OVER OUTPUT ALREADY SHOWN is told the same way, over
  // what the view holds: the output stays, and the code is never printed. It
  // printed "Last read failed (query_failed). Retrying." over it.
  //
  // Mutation: print the code in the branch for a view that holds an answer,
  // or drop what it holds on a failed read, and it goes red.
  test("a failed read over output already shown keeps it and says the engine's words", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false, toFake: ["setTimeout", "clearTimeout"] });
    const said = "The coding sandbox didn’t answer. Try again in a moment.";
    mount(
      PARKED,
      (n) =>
        n === 1
          ? RUNNING
          : new QueryError("unavailable", { code: null, detail: said, retryAfter: 5 }),
      { selected: "run:L1" },
    );
    await flush();
    expect(screen.getByText("running go test ./...")).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS);
    });
    expect(screen.getByText(said)).toBeTruthy();
    expect(screen.getByText("running go test ./...")).toBeTruthy();
    for (const code of ["unavailable", "query_failed"]) {
      expect(screen.queryByText(new RegExp(code))).toBeNull();
    }
  });

  // A REFUSAL NO WAIT CLEARS ENDS THE POLL: its zero `retry_after` is the
  // engine saying nothing should ask again on a timer, and asked every three
  // seconds it was answered the same each time and logged at warn on the
  // box's host each time. One a wait clears keeps asking, on that wait in
  // place of the three seconds: at nought, five and ten seconds.
  //
  // Mutation: keep polling on a refusal with no wait, and the first row goes
  // red; stop on every refusal, or ask on the poll's three seconds, and the
  // second does.
  test("a refusal no wait clears stops the poll, and one a wait clears does not", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false, toFake: ["setTimeout", "clearTimeout"] });
    for (const [retryAfter, asks] of [
      [0, 1],
      [5, 3],
    ] as const) {
      const { asked } = mount(
        PARKED,
        new QueryError("unavailable", {
          code: null,
          detail: "The coding sandbox isn’t set up for this.",
          retryAfter,
        }),
        { selected: "run:L1" },
      );
      await flush();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });
      expect(asked).toHaveLength(asks);
      cleanup();
    }
  });

  test("a run that has written nothing says so, which is not a silent host", async () => {
    mount(
      PARKED,
      { ...RUNNING, output: { ...RUNNING.output!, text: "", source: "none" } },
      { selected: "run:L1" },
    );
    expect(await screen.findByText("No output yet.")).toBeTruthy();
  });

  // IT HOLDS WHAT IT IS SENT AND FOLLOWS THE END until the reader scrolls up,
  // when their place holds and Jump to latest takes them back. Mutation: drop
  // the follow, or follow regardless of the reader, and it goes red.
  test("accumulates what it is sent and follows the end until the reader scrolls up", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false, toFake: ["setTimeout", "clearTimeout"] });
    const lines = [
      "[tool 1] bash: go build\n",
      "[tool 2] bash: go vet\n",
      "[tool 3] bash: go test\n",
    ];
    let end = 0;
    const answer = (n: number): ExecutorTailAnswer => {
      const text = lines[Math.min(n, lines.length) - 1]!;
      const start = end;
      end += text.length;
      return {
        outcome: "tail",
        turn_id: "turn-1",
        launch_id: "L1",
        node: "node-b",
        output: {
          text,
          source: "transcript",
          cut: false,
          as_of: iso(59_000),
          finished: false,
          behind: 0,
          reset: n === 1,
          epoch: "transcript@0",
          start,
          end,
          digest: `d${end}`,
        },
      };
    };
    const { asked } = mount(PARKED, answer, { selected: "run:L1" });
    await flush();
    const log = document.querySelector(".live-output [role='log']") as HTMLElement;
    expect(log.textContent).toContain("go build");
    Object.defineProperty(log, "scrollHeight", { configurable: true, value: 1_000 });
    Object.defineProperty(log, "clientHeight", { configurable: true, value: 100 });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS);
    });
    expect(log.textContent).toContain("go build");
    expect(log.textContent).toContain("go vet");
    expect(asked[1]).toEqual({
      turn_id: "turn-1",
      launch_id: "L1",
      epoch: "transcript@0",
      after: lines[0]!.length,
      digest: `d${lines[0]!.length}`,
    });
    expect(log.scrollTop).toBe(900);

    log.scrollTop = 200;
    fireEvent.scroll(log);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS);
    });
    expect(log.textContent).toContain("go test");
    expect(log.scrollTop).toBe(200);
    expect(screen.getByRole("button", { name: /Jump to latest/ })).toBeTruthy();
  });

  // A LAUNCH STILL BEING SET UP IS ASKED ABOUT AGAIN, and is not called stopped.
  test("a launch being set up keeps the poll going", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false, toFake: ["setTimeout", "clearTimeout"] });
    const { asked } = mount(
      PARKED,
      { outcome: "launching", turn_id: "turn-1", launch_id: "L1", status: "launching" },
      { selected: "run:L1" },
    );
    await flush();
    expect(screen.getByText("Setting up. Output appears when the agent starts.")).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS * 2);
    });
    expect(asked.length).toBeGreaterThan(1);
  });

  test("a run that stopped running stops the poll", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false, toFake: ["setTimeout", "clearTimeout"] });
    const { asked } = mount(
      PARKED,
      {
        outcome: "not_running",
        turn_id: "turn-1",
        launch_id: "L1",
        status: "awaiting_clarification",
      },
      { selected: "run:L1" },
    );
    await flush();
    expect(screen.getByText("Waiting for an answer.")).toBeTruthy();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS * 3);
    });
    expect(asked).toHaveLength(1);
  });
});

// A COLLECTED LAUNCH'S SPAN SAYS WHAT ITS RECORD DOES NOT LIST. The record
// holds the delivered refs to a byte bound and counts the rest, so the span's
// "Delivered" names how many more the executor's report holds rather than
// showing the listed part as all of it.
//
// Mutation: join `deliveredRefs` alone, as the span did, and the count is
// gone.
describe("what a live view says it holds", () => {
  // IT SAYS IT IS CATCHING UP, by how much, while the host's reading is
  // behind, and what it no longer holds once it dropped its front.
  //
  // Mutation: leave `behind` out of the line, and a view showing a short text
  // reads as the whole of what the executor wrote.
  test("says it is catching up while its reading is behind", () => {
    expect(holdingLine({ ...EMPTY_VIEW, text: "one\n" })).toBe("");
    expect(holdingLine({ ...EMPTY_VIEW, text: "one\n", behind: 4096 })).toBe(
      "catching up, 4.0 KiB not read yet",
    );
    expect(holdingLine({ ...EMPTY_VIEW, text: "one\n", behind: 4096, dropped: 2048 })).toBe(
      "catching up, 4.0 KiB not read yet; the last 4 B held; 2.0 KiB earlier not held here",
    );
  });
});

describe("a collected launch's span", () => {
  test("names the refs its record does not list", async () => {
    const run = phaseRecord({
      key: "turn-1|execute|1|L1",
      launch: true,
      harness: "claude-code",
      launchId: "L1",
      at: iso(31_000),
      durationMs: 30_000,
      deliveredRefs: ["https://github.com/acme/api/pull/1"],
      deliveredRefsElided: 3,
    });
    mount(PARKED, RUNNING, { phases: [run] });
    await flush();
    fireEvent.click(screen.getByRole("button", { name: /^Launch/ }));
    await flush();
    expect(
      screen.getByText("https://github.com/acme/api/pull/1 (+3 more its report names)"),
    ).toBeTruthy();
  });
});

describe("a person's note", () => {
  test("is drawn at the round that read it, or as expired", async () => {
    const events = [
      ...PARKED,
      event("agent_turn_steered", 2_000, {
        note_id: "n1",
        outcome: "delivered",
        phase: "execute",
        iteration: 1,
        round: 3,
        boundary: "round",
        note: "use staging",
        steered_by: "jane",
        steered_by_kind: "human",
      }),
      event("agent_turn_steered", 3_000, { note_id: "n2", outcome: "expired", note: "too late" }),
    ];
    const marks = steerMarks(events, "turn-1");
    expect(marks.map((m) => [m.outcome, m.spanId])).toEqual([
      ["delivered", "turn-1|execute|1.r3"],
      ["expired", ""],
    ]);
    // THE SENDER BY NAME, as every other attribution is drawn: the record
    // carries the handle, and "from jane" beside "Jane Founder" everywhere
    // else read as two people.
    mount(events, RUNNING, {
      org: { name: "Acme", roles: [{ name: "Jane Founder", handle: "jane", kind: "human" }] },
    });
    await flush();
    expect(screen.getByText(/read at round 3 of Execute · from Jane Founder/)).toBeTruthy();
    // NEUTRAL, because the reader is not always the sender.
    expect(screen.getByText("the turn finished before it read the note")).toBeTruthy();
    expect(screen.getByText("delivered")).toBeTruthy();
    expect(screen.getByText("expired")).toBeTruthy();
  });

  // A READ INSIDE A LAUNCH IS THE EXECUTOR'S: the engine's loop was parked
  // while the executor worked, so the note is drawn on the launch's bar — the
  // span the trace gives it — and said as the kind of step that read it.
  test("a read inside a launch is drawn on the launch's bar, in the words of its step", async () => {
    const read = (note_id: string, ms: number, boundary: string) =>
      event("agent_turn_steered", ms, {
        note_id,
        outcome: "delivered",
        phase: "execute",
        iteration: 1,
        round: 1,
        boundary,
        launch_id: "L1",
        note: `note ${note_id}`,
      });
    const events = [
      ...PARKED,
      read("b", 1_100, "brief"),
      read("t", 2_000, "tool_batch"),
      read("f", 3_000, "finish"),
      read("s", 4_000, "step"),
      // A ROUND OF THE ENGINE'S OWN LOOP, the review's, names no launch.
      event("agent_turn_steered", 5_000, {
        note_id: "rev",
        outcome: "delivered",
        phase: "review",
        iteration: 1,
        round: 2,
        boundary: "round",
      }),
    ];
    const marks = steerMarks(events, "turn-1");
    expect(marks.map((m) => [m.noteId, m.boundary, m.spanId])).toEqual([
      ["b", "brief", "run:L1"],
      ["t", "tool_batch", "run:L1"],
      ["f", "finish", "run:L1"],
      ["s", "step", "run:L1"],
      ["rev", "round", "turn-1|review|1.r2"],
    ]);
    mount(events, RUNNING);
    await flush();
    for (const words of [
      "read by the executor in Execute, in its brief",
      "read by the executor in Execute, after a tool batch",
      "read by the executor in Execute, as it was finishing",
      "read by the executor in Execute, at its next step",
      "read at round 2 of Review",
    ]) {
      expect(screen.getByText(new RegExp(words))).toBeTruthy();
    }
    // AND THE LAUNCH'S ROW CARRIES THE MARK.
    const run = screen.getByRole("button", { name: /^Launch/ });
    expect(within(run).getByText("note")).toBeTruthy();
  });

  // A STEP THIS BUILD CANNOT NAME — one a newer build names, or none, which no
  // build writes — is the turn's read, placed on the launch its record names and
  // never on a round of the engine's loop.
  test("a boundary this build does not know is never drawn or said as a round", async () => {
    const read = (note_id: string, ms: number, fields: Record<string, unknown>) =>
      event("agent_turn_steered", ms, {
        note_id,
        outcome: "delivered",
        phase: "execute",
        iteration: 1,
        round: 1,
        note: `note ${note_id}`,
        ...fields,
      });
    const events = [
      ...PARKED,
      read("new", 1_500, { boundary: "checkpoint", launch_id: "L1" }),
      read("unplaced", 2_500, { boundary: "checkpoint" }),
      read("none", 3_500, {}),
    ];
    const marks = steerMarks(events, "turn-1");
    expect(marks.map((m) => [m.noteId, m.boundary, m.spanId])).toEqual([
      ["new", "unknown", "run:L1"],
      ["unplaced", "unknown", ""],
      ["none", "unknown", ""],
    ]);
    mount(events, RUNNING);
    await flush();
    expect(screen.getAllByText(/read by the turn in Execute/)).toHaveLength(3);
    expect(screen.queryByText(/read at round/)).toBeNull();
  });

  // EVERY END THE RECORD KNOWS, said as it is and drawn at its step: a note a
  // step took for a reader that never had it is MISSED there, said as never
  // reaching its reader and, for a review's round, as never handed over; one
  // handed to the executor that never confirmed it is UNCONFIRMED at that job,
  // its session maybe holding it; one a later launch's brief told again is
  // DELIVERED at that brief, said as told again after a step that never handed
  // it over; and an outcome this build cannot name is said as that, drawn
  // nowhere, never as expired, which said the turn finished before reading a
  // note a newer step may have read. No end says more than its record does.
  test("a missed, an unconfirmed, a retold and an unknown end are each said as what the record knows", async () => {
    const end = (note_id: string, ms: number, fields: Record<string, unknown>) =>
      event("agent_turn_steered", ms, { note_id, note: `note ${note_id}`, ...fields });
    const events = [
      ...PARKED,
      end("m", 1_500, {
        outcome: "missed",
        phase: "execute",
        iteration: 1,
        round: 1,
        boundary: "tool_batch",
        launch_id: "L1",
      }),
      end("mr", 2_500, {
        outcome: "missed",
        phase: "review",
        iteration: 1,
        round: 2,
        boundary: "round",
      }),
      end("u", 3_000, {
        outcome: "unconfirmed",
        phase: "execute",
        iteration: 1,
        round: 1,
        boundary: "step",
        launch_id: "L1",
      }),
      end("r", 3_200, {
        outcome: "delivered",
        phase: "execute",
        iteration: 1,
        round: 1,
        boundary: "brief",
        launch_id: "L1",
        retold: true,
      }),
      // A RETELLING NAMED ON A NOTE THAT WAS NOT DELIVERED is no retelling.
      end("e", 3_300, { outcome: "expired", retold: true }),
      end("x", 3_500, {
        outcome: "forgotten",
        phase: "execute",
        boundary: "step",
        launch_id: "L1",
      }),
    ];
    const marks = steerMarks(events, "turn-1");
    expect(marks.map((m) => [m.noteId, m.outcome, m.spanId, m.retold])).toEqual([
      ["m", "missed", "run:L1", false],
      ["mr", "missed", "turn-1|review|1.r2", false],
      ["u", "unconfirmed", "run:L1", false],
      ["r", "delivered", "run:L1", true],
      ["e", "expired", "", false],
      ["x", "unknown", "", false],
    ]);
    mount(events, RUNNING);
    await flush();
    for (const words of [
      "taken for the executor in Execute, after a tool batch, but it never reached it",
      "taken at round 2 of Review but never handed over",
      "handed to the executor in Execute, at its next step, which never confirmed reading it " +
        "\\(its session may hold it\\)",
      "read by the executor in Execute, in its brief, told again after a step that never handed it over",
      "this version of the dashboard cannot say what became of it",
    ]) {
      expect(screen.getByText(new RegExp(words))).toBeTruthy();
    }
    expect(screen.queryByText(/carried it on/)).toBeNull();
    expect(screen.getAllByText("the turn finished before it read the note")).toHaveLength(1);
    for (const tag of ["missed", "unconfirmed", "unknown", "delivered"]) {
      expect(screen.getAllByText(tag).length).toBeGreaterThan(0);
    }
    // THE LAUNCH'S BADGE SAYS EVERY END AT ITS STEPS.
    const badge = within(screen.getByRole("button", { name: /^Launch/ }))
      .getByText("note")
      .closest("[title]")!;
    expect(badge.getAttribute("title")).toBe(
      "Your note was taken here and never reached its reader; Your note was handed over here and never confirmed; " +
        "Your note was read here",
    );
  });

  // A HOOK'S SERVE ITS JOB'S WHOLE SESSION PROVES IT NEVER TOOK IS MISSED AT
  // ITS TOOL BATCH: the hook's answer carried the note, so it was handed over,
  // and the model it was for never had it. The badge and the line say that it
  // never reached its reader, never that it was not handed over, which said
  // the hook's answer carried nothing.
  test("a hook's serve its job's whole session proves it never took is said as never reaching its reader", async () => {
    const events = [
      ...PARKED,
      event("agent_turn_steered", 2_000, {
        note_id: "h",
        outcome: "missed",
        phase: "execute",
        iteration: 1,
        round: 1,
        boundary: "tool_batch",
        launch_id: "L1",
        note: "note h",
      }),
    ];
    mount(events, RUNNING);
    await flush();
    expect(
      screen.getByText(
        /taken for the executor in Execute, after a tool batch, but it never reached it/,
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/never handed/)).toBeNull();
    const badge = within(screen.getByRole("button", { name: /^Launch/ }))
      .getByText("note")
      .closest("[title]")!;
    expect(badge.getAttribute("title")).toBe(
      "Your note was taken here and never reached its reader",
    );
  });

  // A NOTE MISSED AT A STEP THIS BUILD CANNOT NAME says only what `missed`
  // records, that its reader never had it, as the badge on the launch's bar
  // beside it does: a newer build's step may be one that handed it over, as a
  // hook's serve is, so "never handed over" would say more than the record.
  test("a note missed at a step this build cannot name is said as never reaching its reader", async () => {
    const events = [
      ...PARKED,
      event("agent_turn_steered", 2_000, {
        note_id: "n",
        outcome: "missed",
        phase: "execute",
        iteration: 1,
        round: 1,
        boundary: "prompt_submit",
        launch_id: "L1",
        note: "note n",
      }),
    ];
    const marks = steerMarks(events, "turn-1");
    expect(marks.map((m) => [m.noteId, m.outcome, m.boundary, m.spanId])).toEqual([
      ["n", "missed", "unknown", "run:L1"],
    ]);
    mount(events, RUNNING);
    await flush();
    expect(
      screen.getByText(/taken by the turn in Execute, but it never reached its reader/),
    ).toBeTruthy();
    expect(screen.queryByText(/never handed/)).toBeNull();
    const badge = within(screen.getByRole("button", { name: /^Launch/ }))
      .getByText("note")
      .closest("[title]")!;
    expect(badge.getAttribute("title")).toBe(
      "Your note was taken here and never reached its reader",
    );
  });

  // A TURN WHOSE ANSWER HOLDS ITS NOTES AND NOTHING TIMED draws the notes: the
  // node that stored its launch may not have answered the fleet's read, and
  // "Nothing recorded yet" would say nobody sent one.
  //
  // Mutation: decide the empty trace by its spans alone.
  test("a turn with notes and nothing timed draws its notes", async () => {
    mount([event("agent_turn_steered", 2_000, { note_id: "n1", outcome: "expired" })], RUNNING);
    await flush();
    expect(screen.queryByText("Nothing recorded yet.")).toBeNull();
    expect(screen.getByRole("region", { name: "Notes sent to this turn" })).toBeTruthy();
  });

  // NAMED BY ITS HEADING, which a screen reader announces: an `aria-label` on
  // a plain `div` is ignored, so the list had no name and no landmark.
  test("the notes are a region a screen reader can find by name", async () => {
    mount(
      [...PARKED, event("agent_turn_steered", 3_000, { note_id: "n2", outcome: "expired" })],
      RUNNING,
    );
    await flush();
    const region = screen.getByRole("region", { name: "Notes sent to this turn" });
    expect(within(region).getByText("expired")).toBeTruthy();
  });
});

/** A settled turn with three spans on its clock: the turn, a context, a phase. */
const SETTLED = [
  event("agent_turn_started", 0, { started_at: iso(0) }),
  event("prefetch_summary", 500, { started_at: iso(0), duration_ms: 500 }),
  event("executor_launched", 1_000, {
    launch_id: "L1",
    started_at: iso(1_000),
    harness: "claude-code",
  }),
];

const rows = () => screen.getAllByRole("button", { pressed: false }).filter((b) => b.dataset.span);

describe("the waterfall from a keyboard", () => {
  // ONE TAB STOP, and the arrows inside it: a turn of sixteen spans was
  // sixteen presses to walk past on the way to the tabs below.
  test("the rows are one tab stop, and the arrows move between them", async () => {
    mount(SETTLED, RUNNING);
    await flush();
    const all = rows();
    expect(all.length).toBeGreaterThan(2);
    expect(all.filter((b) => b.tabIndex === 0)).toHaveLength(1);
    all[0]!.focus();
    fireEvent.keyDown(all[0]!, { key: "ArrowDown" });
    expect(document.activeElement).toBe(all[1]);
    expect(all[1]!.tabIndex).toBe(0);
    expect(all[0]!.tabIndex).toBe(-1);
    fireEvent.keyDown(all[1]!, { key: "End" });
    expect(document.activeElement).toBe(all[all.length - 1]);
    fireEvent.keyDown(document.activeElement!, { key: "Home" });
    expect(document.activeElement).toBe(all[0]);
  });

  // ESCAPE CLOSES, AND FOCUS GOES HOME: the close button unmounts under the
  // reader's focus, which a browser then drops on the page's top.
  test("Escape closes the open span and puts focus back on its row", async () => {
    const view = mount(SETTLED, RUNNING);
    await flush();
    const run = screen.getByRole("button", { name: /^Launch/ });
    fireEvent.click(run);
    await flush();
    expect(view.selected()).toBe("run:L1");
    fireEvent.keyDown(screen.getByRole("button", { name: "Close the span" }), { key: "Escape" });
    expect(view.selected()).toBe("");
    // The row takes focus a frame after the close, once it is drawn again.
    await waitFor(() => expect(document.activeElement?.getAttribute("data-span")).toBe("run:L1"));
  });
});

describe("a span a reader opens", () => {
  const had = {
    scroll: Element.prototype.scrollIntoView,
    rect: HTMLElement.prototype.getBoundingClientRect,
  };
  afterEach(() => {
    Element.prototype.scrollIntoView = had.scroll;
    HTMLElement.prototype.getBoundingClientRect = had.rect;
  });

  /** Lay the detail out UNDER the rows (a phone, a laptop with the peek) or beside them. */
  function lay(stacked: boolean) {
    HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
      const detail = this.classList.contains("span-detail");
      const rail = this.classList.contains("waterfall");
      const top = detail ? (stacked ? 900 : 100) : 100;
      const bottom = rail ? 880 : detail ? top + 300 : 0;
      return {
        top,
        bottom,
        left: 0,
        right: 0,
        width: 0,
        height: bottom - top,
        x: 0,
        y: top,
      } as DOMRect;
    };
    const scrolled: Element[] = [];
    Element.prototype.scrollIntoView = function (this: Element) {
      scrolled.push(this);
    };
    return scrolled;
  }

  // UNDER SIXTEEN ROWS IS BELOW THE FOLD, so a click that opened it seemed to
  // do nothing: the detail is brought into view and focused where it stacks.
  test("is brought into view and focused when it stacks under the rows", async () => {
    const scrolled = lay(true);
    mount(SETTLED, RUNNING);
    await flush();
    fireEvent.click(screen.getByRole("button", { name: /^Launch/ }));
    await flush();
    const detail = screen.getByRole("region", { name: /^Launch/ });
    expect(scrolled).toEqual([detail]);
    expect(document.activeElement).toBe(detail);
  });

  test("stays where it is, and focus on its row, when it sits beside them", async () => {
    const scrolled = lay(false);
    mount(SETTLED, RUNNING);
    await flush();
    const run = screen.getByRole("button", { name: /^Launch/ });
    run.focus();
    fireEvent.click(run);
    await flush();
    expect(scrolled).toEqual([]);
    expect(document.activeElement).toBe(run);
  });

  // A LINK THAT ARRIVED WITH A SPAN is where the reader was sent: the page
  // does not scroll away from its own header on load.
  test("that a link arrived with is not scrolled to", async () => {
    const scrolled = lay(true);
    mount(SETTLED, RUNNING, { selected: "run:L1" });
    await flush();
    expect(screen.getByRole("region", { name: /^Launch/ })).toBeTruthy();
    expect(scrolled).toEqual([]);
  });

  // THE EYEBROW ONLY WHERE IT ADDS SOMETHING: "Context" over "Context" read
  // as a stutter.
  test("is not headed with its kind twice", async () => {
    mount(SETTLED, RUNNING, { selected: "" });
    await flush();
    const context = rows().find((b) => b.dataset.kind === "context");
    expect(context, "the fixture draws a context span").toBeTruthy();
    fireEvent.click(context!);
    await flush();
    const region = screen.getByRole("region", {
      name: context!.querySelector(".wf-name")!.textContent!,
    });
    const heading = within(region).getAllByText(context!.querySelector(".wf-name")!.textContent!);
    expect(heading).toHaveLength(1);
  });
});

describe("a live tail's announcements", () => {
  // THE STATE IS ANNOUNCED, NEVER THE OUTPUT. The whole block was a polite
  // live region, so every poll read the clock and the new output aloud.
  test("only the state is in a live region, and it holds still across polls", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: false, toFake: ["setTimeout", "clearTimeout"] });
    mount(PARKED, RUNNING, { selected: "run:L1" });
    await flush();
    // The copy action's region speaks only once something is copied.
    const live = [
      ...document.querySelectorAll("[aria-live]:not([aria-live='off']), [role='status']"),
    ];
    const state = live.filter((region) => region.textContent !== "");
    expect(state).toHaveLength(1);
    expect(state[0]!.textContent).toBe("Showing the executor's live output.");
    expect(live.some((region) => region.contains(screen.getByText("running go test ./...")))).toBe(
      false,
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(EXECUTOR_TAIL_POLL_MS);
    });
    expect(document.querySelector(".live-output > [role='status']")!.textContent).toBe(
      "Showing the executor's live output.",
    );
  });

  test("names each state in one sentence", () => {
    expect(liveState(undefined, false)).toBe("Asking the node that runs it.");
    expect(liveState(undefined, true)).toBe("The executor's output could not be read.");
    expect(
      liveState({ outcome: "host_silent", turn_id: "t", launch_id: "L", node: "n" }, false),
    ).toBe("The node that runs it did not answer.");
    expect(
      liveState(
        { outcome: "not_running", turn_id: "t", launch_id: "L", status: "replaced" },
        false,
      ),
    ).toBe("The executor is no longer running.");
  });
});

/**
 * A CALL'S DETAIL COUNTS THE CALLS ITS ROUND MADE THAT NO RECORD LISTS. A
 * collected executor's record keeps its run's head and tail and counts the
 * middle it dropped, all of it the record's one round; a call's detail says how
 * many calls its round asked for, as the round's own Model detail counts them.
 * A host phase's record counts what it drops by tool alone, across its rounds,
 * so no one round's figure claims them: its card says them.
 *
 * Mutation: count the listed calls alone, and one call of a round of sixty-three
 * reads as the round's only call; count a host phase's drops in every round,
 * and each of its rounds claims calls another made.
 */
describe("a call's detail", () => {
  const record = (harness: string) =>
    phaseRecord({
      key: "turn-1|execute|1",
      startedAt: iso(0),
      durationMs: 50_000,
      narration: [{ round: 1, content: "Reading the code.", declined: false }],
      tools: [
        toolCall({ name: "read_file", round: 1, startedAt: iso(2_000), durationMs: 10 }),
        toolCall({ name: "read_file", round: 1, startedAt: iso(3_000), durationMs: 10 }),
      ],
      callsElided: 62,
      harness,
    });

  test("counts the calls its round made that no record lists", () => {
    mount([], RUNNING, { phases: [record("claude-code")], selected: "turn-1|execute|1.r1.t0" });
    expect(screen.getByText(/this round asked for 64 calls/)).toBeTruthy();
  });

  test("lays none of a host phase's dropped calls on one round", () => {
    mount([], RUNNING, { phases: [record("")], selected: "turn-1|execute|1.r1.t0" });
    expect(screen.getByText(/this round asked for 2 calls/)).toBeTruthy();
  });
});

/**
 * A SEALED CALL'S DETAIL SAYS ITS ARGUMENTS ARE SEALED. An executor's call held
 * for a person's approval, and the call they approved, carry `{}` on the
 * execute record only because their arguments ride the run's row sealed, and
 * the approved one's result went to the run sealed: the span's detail says
 * so, in the words the execute card and the executors board use, rather than
 * drawing a call made with nothing that returned nothing.
 *
 * Mutation: draw a sealed call's `{}` and its empty result, and the approved
 * deletion reads as a call made with no arguments that returned nothing.
 */
describe("a sealed call's detail", () => {
  const record = phaseRecord({
    key: "turn-1|execute|1",
    startedAt: iso(0),
    durationMs: 50_000,
    narration: [{ round: 1, content: "Deleting the repository.", declined: false }],
    tools: [
      toolCall({
        name: "gh_delete_repo",
        round: 1,
        startedAt: iso(2_000),
        durationMs: 10,
        held: true,
        result: "held for a person",
      }),
      toolCall({
        name: "gh_delete_repo",
        round: 1,
        startedAt: iso(3_000),
        durationMs: 10,
        approved: true,
      }),
    ],
  });

  test("a held call's arguments are sealed beside the run's question", () => {
    mount([], RUNNING, { phases: [record], selected: "turn-1|execute|1.r1.t0" });
    expect(screen.getByRole("region", { name: "Input" }).textContent).toBe(HELD_ARGUMENTS);
  });

  test("an approved call's arguments and result are sealed", () => {
    mount([], RUNNING, { phases: [record], selected: "turn-1|execute|1.r1.t1" });
    expect(screen.getByRole("region", { name: "Input" }).textContent).toBe(SEALED_ARGUMENTS);
    expect(screen.getByRole("region", { name: "Output" }).textContent).toBe(SEALED_RESULT);
  });
});

/**
 * A CALL WHOSE ARGUMENTS ARE NOT KNOWN SAYS SO, AND WHY. Its `{}` on the
 * execute record is there only because no record holds what it was made with:
 * its arguments were in text that could not be read, or it was still running
 * as its round was read. The span's detail says which, in the words the
 * execute card and the executors board use, rather than drawing the tool
 * called with none; a call made with none is still drawn `{}`.
 *
 * Mutation: draw such a call's `{}`, or tell the two reasons alike, and this
 * goes red.
 */
describe("a call whose arguments are not known", () => {
  const record = phaseRecord({
    key: "turn-1|execute|1",
    startedAt: iso(0),
    durationMs: 50_000,
    narration: [{ round: 1, content: "Posting the summary.", declined: false }],
    tools: [
      toolCall({
        name: "slack_post",
        round: 1,
        startedAt: iso(2_000),
        durationMs: 10,
        failed: true,
        result: "slack_post was NOT run: its arguments could not be read",
        argsUnknown: "unread",
      }),
      toolCall({
        name: "deploy",
        round: 1,
        startedAt: iso(3_000),
        durationMs: 10,
        failed: true,
        result: "still running when its round was read",
        argsUnknown: "unkept",
      }),
      toolCall({ name: "list_files", round: 1, startedAt: iso(4_000), durationMs: 10 }),
    ],
  });

  test("one in text that could not be read says so", () => {
    mount([], RUNNING, { phases: [record], selected: "turn-1|execute|1.r1.t0" });
    expect(screen.getByRole("region", { name: "Input" }).textContent).toBe(
      UNKNOWN_ARGUMENTS.unread,
    );
  });

  test("one still running as its round was read says no record keeps them", () => {
    mount([], RUNNING, { phases: [record], selected: "turn-1|execute|1.r1.t1" });
    expect(screen.getByRole("region", { name: "Input" }).textContent).toBe(
      UNKNOWN_ARGUMENTS.unkept,
    );
  });

  test("one made with none is still drawn as it was made", () => {
    mount([], RUNNING, { phases: [record], selected: "turn-1|execute|1.r1.t2" });
    expect(screen.getByRole("region", { name: "Input" }).textContent).toBe("{}");
  });
});

/** A launch's browser kept with its box, as `executor_browser` answers: nothing to stream. */
const KEPT = {
  v: 1,
  turn_id: "turn-1",
  launch_id: "L1",
  outcome: "box_paused",
  status: "",
  node: "",
  floor: 153,
  browser: {
    state: "ready",
    reason: "",
    cause: "",
    chromium: "158.0.8127.18",
    chromium_major: 158,
    build: "expected",
    sandbox: "required",
    outdated: false,
  },
  running: "",
  checkin: null,
  relay_seen: null,
  watchers: [],
  watchers_more: 0,
  control: null,
  may_control: false,
};

/** A turn parked on one launch still out, announced with a ready browser. */
const PARKED_WITH_BROWSER = [
  PARKED[0]!,
  event("executor_launched", 1_000, {
    launch_id: "L1",
    started_at: iso(1_000),
    harness: "claude-code",
    browser: { state: "ready" },
  }),
];

// A LAUNCH STILL OUT WITH A BROWSER DRAWS IT AFTER ITS LIVE OUTPUT, in one
// reading order with the other two places: what the run says, then what its
// browser shows. A collected launch's span draws none: nothing of its browser
// can be watched any more.
//
// Mutation: draw the panel on a closed span, or before the live output.
test("an open launch span with a browser draws the panel after its live output, a closed one none", async () => {
  mount(PARKED_WITH_BROWSER, RUNNING, { selected: "run:L1", browser: KEPT });
  await flush();
  const detail = document.querySelector<HTMLElement>(".span-detail")!;
  const output = detail.querySelector(".live-output")!;
  const panel = detail.querySelector(".browser-panel")!;
  expect(panel).toBeTruthy();
  expect(output.compareDocumentPosition(panel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  cleanup();

  const collected = phaseRecord({
    key: "turn-1|execute|1|L1",
    launch: true,
    harness: "claude-code",
    launchId: "L1",
    at: iso(31_000),
    durationMs: 30_000,
  });
  mount(PARKED_WITH_BROWSER, RUNNING, { selected: "run:L1", phases: [collected], browser: KEPT });
  await flush();
  expect(document.querySelector(".span-detail")).toBeTruthy();
  expect(document.querySelector(".browser-panel")).toBeNull();
});
