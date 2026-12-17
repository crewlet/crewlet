/**
 * A seat's browser as one place watches it: one status read, off while a
 * stream is open, and one answer, the newest by arrival, for the panel and the
 * box card's row.
 *
 * The stream is the real loop over `fetch` answering the engine's bodies, and
 * the status read is the real `useQuery` over a socket answering from the
 * case, on a faked clock; each picture is decoded as soon as it is asked
 * (`standInDecode`), since jsdom decodes none.
 */

import { act, cleanup, render } from "@testing-library/react";
import { useLayoutEffect } from "react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { REDUCED_MOTION } from "~/components/time/SpanBar.tsx";
import { BROWSER_HOLD_REPORT_WAIT_MS } from "~/contract/browser.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { RUNS_POLL_MS } from "~/lib/runs.ts";
import { LiveSocket, Store, setTabReader } from "~/protocol/index.ts";
import type { ExecutorBrowserAnswer } from "~/protocol/index.ts";
import {
  browserView,
  end,
  fedBody,
  frame,
  hello,
  standInDecode,
  streamAnswer,
  view,
} from "~/test/browserStream.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { NearBy } from "~/test/nearBy.ts";
import { onHoldRecordDue } from "./holdEnds.ts";
import { useBrowserWatch, type BrowserWatch } from "./watch.ts";

const TURN = "turn-7";
const LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";
const NEXT = "1c9e7b3f-2a60-4e3f-8a5d-6f2d9c1e4b7a";
const JPEG = new Uint8Array([0xff, 0xd8, 1, 2, 3, 0xff, 0xd9]);

let uninstall: () => void;
let restoreDecode: () => void;
/** The bodies the engine answered, one a request, fed by the case. */
let bodies: ReturnType<typeof fedBody>[];
/** What the next frames request is answered with, where not a stream. */
let refuse: Response | null;
/** Stops the case's reader of its turn's trace. */
let leave: () => void;

beforeEach(() => {
  vi.useFakeTimers();
  restoreDecode = standInDecode();
  uninstall = setTabReader({
    current: () => "018f3a9c-0000-7000-8000-0000000000aa",
    moved: () => {},
  });
  bodies = [];
  refuse = null;
  leave = () => {};
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => {
      if (refuse) return refuse;
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    }),
  );
});

afterEach(() => {
  cleanup();
  leave();
  restoreDecode();
  uninstall();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  NearBy.made = [];
});

/** A status answer for the job, as `executor_browser` answers: the view without its page. */
function status(extra: Partial<ExecutorBrowserAnswer> = {}): ExecutorBrowserAnswer {
  const { tabs: _tabs, boot: _boot, rev: _rev, ...answer } = browserView(TURN, LAUNCH);
  return { ...answer, ...extra };
}

/** An answer as a newer build sends it: a value this build's types do not allow. */
function sentByNewer(extra: Record<string, unknown>): ExecutorBrowserAnswer {
  return { ...status(), ...extra } as unknown as ExecutorBrowserAnswer;
}

interface Mounted {
  /** Every `executor_browser` the place asked. */
  asked: Record<string, unknown>[];
  /** The watch as the place last drew it. */
  now: () => BrowserWatch;
}

/** An ask the engine has not answered yet, and will not while the case runs. */
const PENDING = Symbol("pending");

/**
 * One place watching LAUNCH, on a page with a box card where `row` holds,
 * whose status read answers each ask with answers' next one (the last again
 * once they run out); an `Error` is a read the engine refused with its
 * message's code, and PENDING one it never answers.
 */
function mount(
  answers: (ExecutorBrowserAnswer | Error | typeof PENDING)[],
  {
    row = true,
    running = true,
    onReplaced,
  }: Partial<{ row: boolean; running: boolean; onReplaced: () => void }> = {},
): Mounted {
  const store = new Store();
  const socket = new LiveSocket(store);
  const asked: Record<string, unknown>[] = [];
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    if (what !== "executor_browser") return Promise.resolve({});
    asked.push(params ?? {});
    const answer = answers[Math.min(asked.length, answers.length) - 1];
    if (answer === PENDING) return new Promise(() => {});
    return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
  }) as typeof socket.query;
  let watch: BrowserWatch | null = null;
  function Place() {
    watch = useBrowserWatch(TURN, LAUNCH, { enabled: true, running, row, onReplaced });
    return <div data-path="panel" ref={watch.ref} />;
  }
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Place />
    </ClientContext.Provider>,
  );
  return { asked, now: () => watch! };
}

/** A device asking for less motion: the panel opens stopped, so each poll's answer is the newest. */
function lessMotion() {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query === REDUCED_MOTION,
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  }));
}

/** An answer for a browser nobody holds. */
const FREE = status({
  control: { phase: "free", epoch: 0, holder: "", you: false, since: null },
});

/** Reads turnId's trace from now on: each hold it is told of as due, and how long from now. */
function dueOf(turnId: string): () => [launch: string, epoch: number, at: number][] {
  const from = Date.now();
  const told: [string, number, number][] = [];
  leave = onHoldRecordDue(turnId, ({ launchId, epoch }) =>
    told.push([launchId, epoch, Date.now() - from]),
  );
  return () => told;
}

/** Let what the clock and the bodies started land. */
const settle = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms));

/** The newest body answered, which a case feeds. */
const latest = () => bodies[bodies.length - 1]!;

/** Feed the newest body records, and let them land. */
async function say(...records: Parameters<ReturnType<typeof fedBody>["send"]>[0]) {
  latest().send(records);
  await settle();
}

/** The outcome the panel says. */
function outcome(watch: BrowserWatch): string {
  const answer = watch.answer;
  if (!answer) return "";
  return answer.kind === "answer" ? answer.answer.outcome : answer.outcome.error;
}

// NO STATUS IS ASKED WHILE A STREAM IS OPEN: a status reply asked before the
// box was kept and landing after the view that says so would put `ready` back
// for as long as the box stays kept. The read asks again as the stream closes.
//
// Mutation: keep the read on while a stream is open, and a poll asks under
// the stream and its stale `ready` lands after the newer view.
test("no status is asked while a stream is open, and one is asked when it closes", async () => {
  const { asked, now } = mount([status(), status({ outcome: "not_running", status: "ended" })]);
  await settle();
  expect(asked).toHaveLength(1);
  expect(bodies).toHaveLength(1);
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH, { outcome: "box_paused" })));
  await settle(RUNS_POLL_MS + 1_000);
  expect(asked, "a status asked while the stream was open").toHaveLength(1);
  expect(outcome(now())).toBe("box_paused");
  await say(end("superseded"));
  expect(now().screen.state).toBe("closed");
  expect(asked).toHaveLength(2);
});

// THE NEWEST BY ARRIVAL, kept across the status read's turning off, which
// empties what it holds: the view the stream sent speaks while it is open,
// and the status answer asked as it closes speaks after it.
//
// Mutations: prefer the status's answer to a view; read the status's data
// directly, which is empty while the stream is open.
test("the answer is the newest of the status's answers and the stream's views, and survives the read's turning off", async () => {
  const { now } = mount([status(), status({ outcome: "not_running", status: "ended" })]);
  await settle();
  expect(outcome(now())).toBe("ready");
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH, { outcome: "helper_silent" })));
  expect(outcome(now())).toBe("helper_silent");
  await say(end("superseded"));
  expect(outcome(now())).toBe("not_running");
});

// A PLACE WITH NO BOX CARD shows the state only through its panel, so it asks
// only while the panel is seen.
//
// Mutation: ask whether or not the panel is seen.
test("on a turn's place the status is asked only while the panel is seen", async () => {
  vi.stubGlobal("IntersectionObserver", NearBy);
  const { asked } = mount([status({ outcome: "withheld" })], { row: false });
  await settle(RUNS_POLL_MS * 2);
  expect(asked, "asked for a panel nobody sees").toHaveLength(0);
  NearBy.near("panel");
  await settle();
  expect(asked).toHaveLength(1);
  NearBy.away("panel");
  await settle(RUNS_POLL_MS * 2);
  expect(asked).toHaveLength(1);
});

// AN ANSWER THIS BUILD CANNOT READ IS NEVER WORDED AS ONE IT CAN: it is held
// apart, said to be unreadable, and the last readable answer stays.
//
// Mutation: hand the unreadable answer on as the newest.
test("a status answer this build cannot read is held apart, and the last readable kept", async () => {
  const newer = sentByNewer({ outcome: "streaming" });
  const { now } = mount([status({ outcome: "withheld" }), newer]);
  await settle();
  expect(outcome(now())).toBe("withheld");
  expect(now().unreadable).toBe(false);
  await settle(RUNS_POLL_MS);
  expect(outcome(now()), "the unreadable answer was handed on").toBe("withheld");
  expect(now().unreadable).toBe(true);
  expect(now().latest).toBe(newer);
});

// THE ROW WORDS AN ANSWER IT CANNOT READ ITSELF, so it is handed the newest as
// it came, a refused view included, while the panel keeps the newest it reads.
//
// Mutation: hand the row the panel's answer.
test("the row is handed the newest answer as it came, an unreadable status answer or a refused view included, while the panel keeps the newest readable", async () => {
  const ready = status();
  const { now } = mount([ready]);
  await settle();
  expect(now().latest).toBe(ready);
  const refused = { ...browserView(TURN, LAUNCH), tabs: null };
  await say(hello(TURN, LAUNCH), view(refused));
  expect(now().latest).toEqual(refused);
  expect(now().unreadable).toBe(true);
  expect(now().answer).toEqual({ kind: "answer", answer: ready });
});

// A LATER LAUNCH IS FOLLOWED AT ONCE, whichever way the engine says so: the
// executor page reads its board again. Once for the news, never per render;
// from a 409 or an end before the state asked as the stream closes answers,
// which these cases never do.
//
// Mutations: call onReplaced on every render; never carry a stop's outcome
// into the answer, and only the state's answer could say replaced.
test("a replaced launch calls onReplaced once, from a status answer, a 409 or an end", async () => {
  const replaced = status({ outcome: "not_running", status: "replaced" });
  const envelope = { error: "not_running", status: "replaced", message: "Not running." };

  // THE POLLS REDRAW THE PLACE while it says replaced, which a call per
  // render would count.
  const fromStatus = vi.fn();
  const byStatus = mount([replaced], { onReplaced: fromStatus });
  await settle();
  await settle(RUNS_POLL_MS * 2);
  expect(byStatus.asked).toHaveLength(3);
  expect(fromStatus).toHaveBeenCalledTimes(1);
  cleanup();

  const from409 = vi.fn();
  refuse = engineJson(envelope, 409);
  const by409 = mount([status(), PENDING], { onReplaced: from409 });
  await settle();
  await settle(RUNS_POLL_MS * 2);
  expect(by409.asked).toHaveLength(2);
  expect(from409).toHaveBeenCalledTimes(1);
  cleanup();

  const fromEnd = vi.fn();
  refuse = null;
  const byEnd = mount([status(), PENDING], { onReplaced: fromEnd });
  await settle();
  await say(hello(TURN, LAUNCH), end("not_running", envelope, 409));
  await settle(RUNS_POLL_MS * 2);
  expect(byEnd.asked).toHaveLength(2);
  expect(fromEnd).toHaveBeenCalledTimes(1);
});

// THE NEWEST VIEW READ, WHATEVER CAME AFTER IT BEFORE THE NEXT RENDER: a chunk
// carrying a readable view and then a refused one lands in one render, and
// the panel answers the readable one while the row is handed the refused.
//
// Mutation: take the answer from the newest view as it came, refused or not,
// and the readable one never reaches it.
test("a readable view and a refused one in one render: the panel answers the readable, the row the refused", async () => {
  const { now } = mount([status({ outcome: "launching" })]);
  await settle();
  const refused = { ...browserView(TURN, LAUNCH), outcome: "streaming" };
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)), view(refused));
  expect(outcome(now())).toBe("ready");
  expect(now().latest).toEqual(refused);
  expect(now().unreadable).toBe(true);
});

// A VIEW RECORD CARRYING NO VIEW IS ONE THIS BUILD CANNOT READ, said so as a
// refused one is, though the row has nothing of it to word.
//
// Mutation: skip a refused view that carried none.
test("a view record carrying no view is unreadable, and the last answer kept", async () => {
  const { now } = mount([status()]);
  await settle();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)), view(null));
  expect(now().unreadable).toBe(true);
  expect(outcome(now())).toBe("ready");
  expect(now().latest?.outcome).toBe("ready");
});

// A PLACE WITH NO BOX CARD STOPS ASKING WHILE ITS PANEL IS AWAY, so the answer
// it holds then is as old as the absence: coming back, it opens a stream only
// on the answer asked as the panel returns, never on the one it held, which
// may say ready of a box the record has kept since.
//
// Mutation: let an answer held across the gap open a stream, and a box its
// record keeps is watched.
test("a place with no box card opens no stream on an answer it held while its panel was away", async () => {
  vi.stubGlobal("IntersectionObserver", NearBy);
  const kept = status({ outcome: "box_paused", running: "", checkin: null, relay_seen: null });
  const { asked } = mount([status(), kept, status()], { row: false });
  NearBy.near("panel");
  await settle();
  expect([asked.length, bodies.length]).toEqual([1, 1]);
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)));
  NearBy.away("panel");
  await settle(RUNS_POLL_MS * 3);
  expect(latest().cancelled).toBe(true);
  NearBy.near("panel");
  await settle();
  expect(asked, "the state asked as the panel came back").toHaveLength(2);
  expect(bodies, "a stream of a box its record keeps").toHaveLength(1);
  await settle(RUNS_POLL_MS);
  expect(asked).toHaveLength(3);
  expect(bodies, "a stream once the state says there is a screen").toHaveLength(2);
});

// AN ANSWER ABOUT THE JOB REPLACES IT, as the read's own data is replaced: a
// reader no longer let read the run's body is handed nothing the last answer
// said, the box's claims among them, and no stream opens on it.
//
// Mutation: read the emptied read as one turned off, and the last answer
// outlives the refusal.
test("a refusal about the job empties the answer, as it empties the read's data", async () => {
  lessMotion();
  const { now } = mount([status(), new Error("unauthorized")]);
  await settle();
  expect(now().latest).not.toBeNull();
  expect(now().mayOpen).toBe(true);
  await settle(RUNS_POLL_MS);
  expect(now().error).toBe("unauthorized");
  expect([now().latest, now().answer, now().mayOpen]).toEqual([null, null, false]);
});

// THE ROW IS HANDED EACH VIEW IN THE RENDER THAT DRAWS IT: what the box card
// words, and whether it can read it, are the newest source as of every
// committed render, never the one before it.
//
// Mutation: hand the views to the row in an effect, and the render that
// draws a view still hands the row the status answer before it.
test("every committed render hands the row the newest view as it came, and says whether it reads it", async () => {
  const commits: { received: unknown; latest: unknown; refused: boolean; unreadable: boolean }[] =
    [];
  const store = new Store();
  const socket = new LiveSocket(store);
  socket.query = ((what: string) =>
    Promise.resolve(what === "executor_browser" ? status() : {})) as typeof socket.query;
  function Place() {
    const watch = useBrowserWatch(TURN, LAUNCH, { enabled: true, running: true, row: true });
    useLayoutEffect(() => {
      commits.push({
        received: watch.screen.received,
        latest: watch.latest,
        refused: watch.screen.viewRefused,
        unreadable: watch.unreadable,
      });
    });
    return <div ref={watch.ref} />;
  }
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Place />
    </ClientContext.Provider>,
  );
  await settle();
  const silent = browserView(TURN, LAUNCH, { outcome: "helper_silent" });
  const newer = { ...browserView(TURN, LAUNCH), outcome: "streaming" };
  await say(hello(TURN, LAUNCH), view(silent));
  await say(view(newer));
  const viewed = commits.filter((c) => c.received !== null);
  expect(viewed.map((c) => c.received)).toContainEqual(newer);
  for (const c of viewed) {
    expect(c.latest).toEqual(c.received);
    expect(c.unreadable).toBe(c.refused);
  }
});

/**
 * One place following a launch the case moves, on a page with a box card where
 * `row` holds; `drawn` is the watch as every committed render drew it.
 */
function follow(answers: (ExecutorBrowserAnswer | Error | typeof PENDING)[], { row = true } = {}) {
  const store = new Store();
  const socket = new LiveSocket(store);
  const asked: Record<string, unknown>[] = [];
  socket.query = ((what: string, params?: Record<string, unknown>) => {
    if (what !== "executor_browser") return Promise.resolve({});
    asked.push(params ?? {});
    const answer = answers[Math.min(asked.length, answers.length) - 1];
    if (answer === PENDING) return new Promise(() => {});
    return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
  }) as typeof socket.query;
  const drawn: BrowserWatch[] = [];
  function Place({ launch }: { launch: string }) {
    const watch = useBrowserWatch(TURN, launch, { enabled: true, running: true, row });
    useLayoutEffect(() => {
      drawn.push(watch);
    });
    return <div data-path="panel" ref={watch.ref} />;
  }
  const tree = (launch: string) => (
    <ClientContext.Provider value={{ store, socket }}>
      <Place launch={launch} />
    </ClientContext.Provider>
  );
  const { rerender } = render(tree(LAUNCH));
  return {
    asked,
    drawn,
    now: () => drawn[drawn.length - 1]!,
    move: (launch: string) => rerender(tree(launch)),
  };
}

// A LATER LAUNCH TAKES THE PANEL WITH ITS FIRST ANSWER: until then the place
// keeps the last picture of the launch it followed, its stream closed, and
// says it was replaced. A failure to answer leaves it, and an answer naming
// another job is never the later launch's.
//
// Mutations: drop the last picture as the place moves on, and a page moving
// to the next launch draws nothing until it answers; take any answer the read
// holds as the later launch's, and the replaced launch's own speaks for it.
test("a later launch takes the panel with its first answer, the replaced one's last picture kept until then", async () => {
  const { asked, now, move } = follow([
    status(),
    status({ outcome: "not_running", status: "replaced" }),
    new Error("unavailable"),
    status({ launch_id: NEXT, outcome: "launching" }),
  ]);
  await settle();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH)), frame(JPEG));
  const picture = now().screen.frame;
  expect(picture).not.toBeNull();
  move(NEXT);
  await settle();
  expect(latest().cancelled, "the replaced launch's stream").toBe(true);
  expect(asked.at(-1)).toEqual({ turn_id: TURN, launch_id: NEXT });
  expect([now().replaced, now().screen.frame, now().answer, now().latest, now().mayOpen]).toEqual([
    true,
    picture,
    null,
    null,
    false,
  ]);
  await settle(RUNS_POLL_MS);
  expect(now().error, "the read failed to answer").toBe("unavailable");
  expect([now().replaced, now().screen.frame]).toEqual([true, picture]);
  await settle(RUNS_POLL_MS);
  expect(asked.at(-1)).toEqual({ turn_id: TURN, launch_id: NEXT });
  expect(now().replaced).toBe(false);
  expect(now().screen.frame).toBeNull();
  expect(now().answer).toEqual({
    kind: "answer",
    answer: status({ launch_id: NEXT, outcome: "launching" }),
  });
  expect(now().mayOpen).toBe(true);
});

// A READ'S FAILURE IS ITS LAUNCH'S. A turn's place that moves to the next
// launch with no picture held follows it at once, and draws no failure of the
// launch before: the status read the last launch failed is not the next
// one's, so nothing is drawn failing, from the render that names it, until
// the next launch's own read settles, and then that one's failure is.
//
// Mutation: report the status read's refusal across a change of its
// parameters, and the next launch is drawn failing with the last one's.
test("on a turn's place a launch change with no picture held draws no failure of the launch before", async () => {
  vi.stubGlobal("IntersectionObserver", NearBy);
  const { asked, drawn, now, move } = follow([new Error("unavailable"), new Error("timeout")], {
    row: false,
  });
  NearBy.near("panel");
  await settle();
  expect(now().error).toBe("unavailable");
  expect(now().screen.frame).toBeNull();
  const from = drawn.length;
  move(NEXT);
  expect(asked.at(-1)).toEqual({ turn_id: TURN, launch_id: NEXT });
  const naming = drawn.slice(from).map((w) => [w.replaced, w.error, w.refusal]);
  expect(naming.length, "renders naming the next launch").toBeGreaterThan(0);
  expect(naming, "a render naming the next launch before its read settled").toEqual(
    naming.map(() => [false, null, null]),
  );
  await settle();
  expect(now().error, "the next launch's own failure").toBe("timeout");
});

// A HOLD IS OVER WHERE THE BROWSER THE ANSWERS SHOWED HELD IS FREE, OR HELD AT
// ANOTHER EPOCH, OR ITS JOB IS PARKED OR OVER, which says nothing of control:
// nowhere else. Not where its taking comes to be held, nor at any other answer
// with no word of control, a silent node's, after which it may be held still.
//
// Mutations, each red: read a silent node's answer as a free browser's; tell of
// a hold as its taking is held; tell of one only where the browser is free; say
// nothing at a park, or as the job is over.
test("a hold the answers showed live is told of as it is over, and at no other answer", async () => {
  lessMotion();
  const held = (epoch: number, phase: "taking" | "held" = "held") =>
    status({
      control: { phase, epoch, holder: "jane", you: false, since: "2026-06-15T12:00:00Z" },
    });
  const unsaid = status({ outcome: "owner_silent", node: "node-b" });
  const parked = status({ outcome: "box_paused" });
  const over = status({ outcome: "not_running", status: "ended" });
  const answers = [
    FREE,
    held(3, "taking"),
    held(3),
    unsaid,
    held(3),
    unsaid,
    FREE,
    FREE,
    held(4, "taking"),
    held(5),
    parked,
    parked,
    held(6),
    over,
  ];
  const due = dueOf(TURN);
  mount(answers);
  await settle();
  for (const _ of answers) await settle(RUNS_POLL_MS);
  /** When a hold seen over at the nth answer is told of. */
  const after = (n: number) => n * RUNS_POLL_MS + BROWSER_HOLD_REPORT_WAIT_MS + 2_000;
  expect(due()).toEqual([
    [LAUNCH, 3, after(6)],
    [LAUNCH, 4, after(9)],
    [LAUNCH, 5, after(10)],
    [LAUNCH, 6, after(13)],
  ]);
});

// ANOTHER JOB'S ANSWER SAYS NOTHING OF THIS ONE'S HOLD: a place that moves to
// the run's next launch is answered for that one.
//
// Mutation: end the hold shown at whatever job's answer comes next.
test("a place that moves to another launch tells of no hold by that launch's answer", async () => {
  lessMotion();
  const due = dueOf(TURN);
  const { move } = follow([
    status({
      control: {
        phase: "held",
        epoch: 3,
        holder: "jane",
        you: false,
        since: "2026-06-15T12:00:00Z",
      },
    }),
    { ...FREE, launch_id: NEXT },
  ]);
  await settle();
  move(NEXT);
  await settle();
  await settle(2 * RUNS_POLL_MS);
  expect(due()).toEqual([]);
});

/** The browser held by jane at epoch, as a view or an answer says it. */
const heldAt = (epoch: number) => ({
  phase: "held" as const,
  epoch,
  holder: "jane",
  you: false,
  since: "2026-06-15T12:00:00Z",
});

/** How long after a hold is seen over its record is due. */
const DUE = BROWSER_HOLD_REPORT_WAIT_MS + 2_000;

// WHILE THE PANEL STREAMS, A HOLD'S END ARRIVES AS THE STREAM'S VIEW: the
// status read is off while a stream is open, so for every reader but one asking
// for less motion, this is how a hold is seen over.
//
// Mutations, each red: read no control off a stream's view; end nothing while
// the stream is live.
test("a hold a stream's view showed live is told of as its next view frees it", async () => {
  const due = dueOf(TURN);
  const { now } = mount([status()]);
  await settle();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH, { rev: 1, control: heldAt(3) })));
  expect(now().screen.state).toBe("live");
  await say(view(browserView(TURN, LAUNCH, { rev: 2, control: FREE.control })));
  await settle(DUE);
  expect(due()).toEqual([[LAUNCH, 3, DUE]]);
});

// A HOLD THE STATUS READ SHOWED, freed by the stream's first view, is over: the
// two are one watch's answers, the newest by arrival.
//
// Mutation: end only a hold a stream's view showed.
test("a hold a status answer showed is told of as the stream's first view frees it", async () => {
  const due = dueOf(TURN);
  mount([status({ control: heldAt(3) })]);
  await settle();
  await say(
    hello(TURN, LAUNCH),
    view(browserView(TURN, LAUNCH, { rev: 1, control: FREE.control })),
  );
  await settle(DUE);
  expect(due()).toEqual([[LAUNCH, 3, DUE]]);
});

// A HOLD LIVE AS THE STREAM ENDS WITH ITS JOB is over with the job, which the
// status asked as the stream closes says.
//
// Mutation: end nothing while the stream is live, nor at the answer after it.
test("a hold live as the stream ends with its job is told of", async () => {
  const due = dueOf(TURN);
  mount([status(), status({ outcome: "not_running", status: "ended" })]);
  await settle();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH, { rev: 1, control: heldAt(3) })));
  await say(
    end("not_running", { error: "not_running", status: "ended", message: "Not running." }, 409),
  );
  await settle(DUE);
  expect(due().map(([launch, epoch]) => [launch, epoch])).toEqual([[LAUNCH, 3]]);
});

// AND BY THE STREAM'S OWN END where nothing answers the status asked as it
// closes, a silent node's: that end says the job is over.
//
// Mutation: read a job's end off a status answer alone.
test("a hold live as the stream ends with its job is told of by that end alone", async () => {
  const due = dueOf(TURN);
  mount([status(), PENDING]);
  await settle();
  await say(hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH, { rev: 1, control: heldAt(3) })));
  await say(
    end("not_running", { error: "not_running", status: "ended", message: "Not running." }, 409),
  );
  await settle(DUE);
  expect(due()).toEqual([[LAUNCH, 3, DUE]]);
});
