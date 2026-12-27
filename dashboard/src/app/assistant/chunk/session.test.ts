/**
 * The session's own wiring to the engine: a turn is read again wherever the
 * engine resumes it without a stream to hear it on. A page action this tab
 * applied resumes the turn only once the page has reported, and a refused
 * decision (stale, expired) resumes it with that result.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, expect, test, vi } from "vitest";
import { eventually } from "~/test/settle.ts";
import type { AssistantProposalCard } from "~/contract/assistant.ts";
import {
  createAssistantStreamParser,
  type AssistantFrameOf,
  type AssistantNarrowFrame,
} from "~/protocol/assistantWire.ts";
import { EVERY_QUESTION, session as floors } from "~/protocol/session.ts";
import { repoRoot } from "~/test/engineFiles.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { on as onBus } from "../bus.ts";

const { call, openTurnStream, streams, refuseApproval } = vi.hoisted(() => {
  const streams: {
    url: string;
    lastEventId?: string;
    frame: (f: unknown) => void;
    stop: (r: unknown) => void;
    state: (s: string, since: number | null) => void;
    ended: () => void;
    closed: boolean;
  }[] = [];
  const refuseApproval: { error: Error | null } = { error: null };
  return {
    streams,
    refuseApproval,
    call: vi.fn(async (route: string, ..._rest: unknown[]) => {
      switch (route) {
        case "POST /assistant/conversations":
          return { conversation: { id: "c1", title: "" } };
        case "POST /assistant/conversations/{id}/turns":
          return {
            turn_id: "t1",
            stream_url: "/assistant/conversations/c1/stream?turn=t1",
            after_seq: 0,
          };
        case "POST /assistant/proposals/{id}/approve":
          if (refuseApproval.error) throw refuseApproval.error;
          return { proposal: { state: "applied" }, turn_id: "t1", stream_url: null };
        default:
          return { proposal: { state: "declined" }, turn_id: "t", stream_url: null };
      }
    }),
    openTurnStream: vi.fn(
      (
        url: string,
        handlers: {
          frame: (f: unknown) => void;
          stop: (r: unknown) => void;
          state: (s: string, since: number | null) => void;
          ended?: () => void;
        },
        options: { lastEventId?: string } = {},
      ) => {
        const stream = {
          url,
          lastEventId: options.lastEventId,
          frame: handlers.frame,
          stop: handlers.stop,
          state: handlers.state,
          ended: () => handlers.ended?.(),
          closed: false,
        };
        streams.push(stream);
        // AS THE STREAM'S OWN CLOSE DOES: it says it closed, and nothing more.
        return {
          close: () => {
            if (stream.closed) return;
            stream.closed = true;
            handlers.state("closed", null);
          },
        };
      },
    ),
  };
});

vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
  openTurnStream,
}));

vi.mock("./pageActions.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./pageActions.ts")>()),
  takeAction: vi.fn(async () => true),
}));

vi.mock("./browserActions.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./browserActions.ts")>()),
  takeBrowserAction: vi.fn(async () => true),
}));

const {
  approve,
  ask,
  conversation,
  stop,
  deleteRefusal,
  decisionFailure,
  newConversation,
  onTurnDone,
  openConversation,
  openFailure,
  reconnect,
  send,
  sendRefusalOf,
  resetSessionForTest,
} = await import("./session.ts");
const { readRefusal, RestError } = await import("~/protocol/rest.ts");
const { takeAction } = await import("./pageActions.ts");
const { takeBrowserAction } = await import("./browserActions.ts");
const { bindTurn, holdScope, noteUnconfirmed, scopeOf, unconfirmedOf } =
  await import("~/lib/desktop/scopes.ts");

afterEach(() => {
  call.mockClear();
  openTurnStream.mockClear();
  streams.length = 0;
  resetSessionForTest();
});

const proposal = {
  proposal_id: "p1",
  digest: `sha256:${"a".repeat(64)}`,
} as AssistantProposalCard;

test("after a page action this tab applied, the turn is read again from its last frame", async () => {
  await send("Filter my work to the engineer", null);
  expect(streams).toHaveLength(1);
  const action = {
    v: 1,
    conversation_id: "c1",
    turn_id: "t1",
    seq: 3,
    at: "2026-10-25T09:00:42Z",
    kind: "action",
    action: {
      action_id: "a1",
      name: "work.filter.apply",
      source_revision: "worklet-tasks@1",
      payload: { assignee: "engineer" },
      confirm: "none",
    },
  } as unknown as AssistantNarrowFrame;
  streams[0]!.frame(action);
  await eventually(() => expect(streams).toHaveLength(2));
  expect(streams[1]!.url).toBe("/assistant/conversations/c1/stream?turn=t1");
  expect(streams[1]!.lastEventId).toMatch(/^t1/);
});

const CONVERSATION_WITH_THEM = "0199c0de-0000-7000-8000-0000000000aa";

/** The card of `proposal` once applied, its receipt taking the person to `href` where it has one. */
function appliedFrame(href: string | undefined, seq = 5): AssistantNarrowFrame {
  return {
    v: 1,
    conversation_id: "c1",
    turn_id: "t1",
    seq,
    at: "2026-10-25T09:00:42Z",
    kind: "card",
    card: {
      card_id: "card-p1",
      message_id: "m1",
      card: {
        type: "proposal",
        proposal: {
          ...proposal,
          scope: "server",
          tool: "hand_over_chat",
          title: "Continue with Backend engineer",
          approve_label: "Approve and continue there",
          expires_at: "2026-10-25T09:15:00Z",
          changes: [{ kind: "added", field: "body", label: "Message", to: [{ text: "Why?" }] }],
          state: "applied",
          receipt: {
            summary: [{ text: "Continues with Backend engineer" }],
            ...(href === undefined
              ? {}
              : { open: { label: "Backend engineer", screen: "chatlet", href } }),
          },
        },
      },
    },
  } as unknown as AssistantNarrowFrame;
}

/** Every page the assistant moved this tab to while `run` ran. */
async function movesOf(run: () => Promise<void>): Promise<string[][]> {
  const moves: string[][] = [];
  const off = onBus("assistant.navigation.open", ({ path }) => moves.push([...path]));
  try {
    await run();
  } finally {
    off();
  }
  return moves;
}

// A CHAT THE PERSON HANDED OVER GOES ON WHERE THE CARD SAID: the tab that
// approved it opens the conversation as the applied card comes back, with no
// second press, and once, however often the card is read again. Mutation: drop
// the once check, and the page moves twice.
test("a hand-over approved in this tab opens its conversation, once", async () => {
  const moves = await movesOf(async () => {
    await send("Why is checkout slow?", null);
    await approve(proposal);
    streams.at(-1)!.frame(appliedFrame(`#/chatlet/${CONVERSATION_WITH_THEM}`));
    streams.at(-1)!.frame(appliedFrame(`#/chatlet/${CONVERSATION_WITH_THEM}`, 6));
  });
  expect(moves).toEqual([["chatlet", CONVERSATION_WITH_THEM]]);
});

// AND NOTHING ELSE MOVES THE PAGE: a change approved in another tab, one whose
// receipt leads nowhere, or an address that is not one of this dashboard's own.
// Mutation: open the receipt's place whichever tab approved it.
test("an applied change moves the page only in the tab that approved it, and only where it leads", async () => {
  const elsewhere = await movesOf(async () => {
    await send("Why is checkout slow?", null);
    streams.at(-1)!.frame(appliedFrame(`#/chatlet/${CONVERSATION_WITH_THEM}`));
  });
  expect(elsewhere).toEqual([]);
  resetSessionForTest();
  for (const href of [undefined, "https://example.com/", "#/no-such-page"]) {
    const moves = await movesOf(async () => {
      await send("Why is checkout slow?", null);
      await approve(proposal);
      streams.at(-1)!.frame(appliedFrame(href));
    });
    expect(moves, String(href)).toEqual([]);
    resetSessionForTest();
  }
});

// A BROWSER CALL IS THE DESKTOP APP'S TO RUN, never the screen's (ADR-0186):
// its frame reaches the browser runner, and the turn it resumes is read again.
// Mutation: hand it to the page actions and the screen is asked to apply it.
test("a browser call's frame goes to the browser runner, and the turn is read again after", async () => {
  await send("Do the plan step in my browser", null);
  vi.mocked(takeAction).mockClear();
  streams[0]!.frame({
    v: 1,
    conversation_id: "c1",
    turn_id: "t1",
    seq: 3,
    at: "2026-10-25T09:00:42Z",
    kind: "action",
    action: {
      action_id: "b1",
      name: "browser.read",
      source_revision: "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f",
      payload: { outline: true },
      confirm: "read",
    },
  } as unknown as AssistantNarrowFrame);
  await eventually(() => expect(streams).toHaveLength(2));
  expect(takeBrowserAction).toHaveBeenCalledWith(
    expect.objectContaining({ name: "browser.read" }),
    expect.objectContaining({ turn: expect.objectContaining({ turn: expect.any(String) }) }),
  );
  expect(takeAction).not.toHaveBeenCalled();
});

// STOP ENDS THE APP'S BROWSER SCOPE THE TURN WORKED IN, beside the engine's
// Stop. Mutation: stop the turn alone and the app's browser keeps working.
test("Stop ends the desktop browser scope its turn was working in", async () => {
  const scope = "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
  const invoke = vi.fn(async () => ({ ended: true }));
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["browser.end"],
    permission: vi.fn(),
    invoke: invoke as never,
    on: vi.fn(() => () => {}) as never,
  };
  try {
    holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
    await send("Do the plan step in my browser.", null, [], "ask", {
      request: { card_id: "card-1", step: "guide-1", scope_id: scope },
      step: { plan_id: "plan-1", step: "guide-1" },
    });
    await stop();
    await eventually(() => expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: scope }));
    expect(scopeOf(scope)).toBeNull();
    expect(call).toHaveBeenCalledWith("POST /assistant/turns/{id}/stop", expect.anything(), {
      id: "t1",
    });
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

/** The desktop app, listing `browser.end`, and the calls it was handed. */
function endingApp() {
  const invoke = vi.fn(async (_method: string, _args?: unknown) => ({ ended: true }));
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["browser.end"],
    permission: vi.fn(),
    invoke: invoke as never,
    on: vi.fn(() => () => {}) as never,
  };
  return invoke;
}

const stepScope = "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
const inBrowser = {
  request: { card_id: "card-1", step: "guide-1", scope_id: stepScope },
  step: { plan_id: "plan-1", step: "guide-1" },
};

// A STEP'S SCOPE NEVER OUTLIVES ITS TURN (ADR-0186): a start the engine
// refused, a turn that ended in any way on this tab's stream, and one a
// transcript shows ended while nobody followed it each end the scope in the
// app. A segment that parks on a browser call does not. Mutation: end a scope
// only on Stop and every case but the park fails.
test("a browser step's scope ends with its turn however the turn ends, and never at a park", async () => {
  const invoke = endingApp();
  const ended = () => invoke.mock.calls.filter((c) => c[0] === "browser.end").length;
  try {
    // REFUSED: the turn never ran.
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    call.mockRejectedValueOnce(new Error("offline"));
    await send("Do the plan step in my browser.", null, [], "ask", inBrowser);
    await eventually(() => expect(ended()).toBe(1));
    expect(scopeOf(stepScope)).toBeNull();

    // PARKED, then ENDED on the stream.
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    await send("Do the plan step in my browser.", null, [], "ask", inBrowser);
    const frame = { v: 1, conversation_id: "c1", turn_id: "t1", at: "2026-10-25T09:00:42Z" };
    streams.at(-1)!.frame({
      ...frame,
      seq: 2,
      kind: "done",
      done: { state: "waiting_for_approval", duration_ms: 10, steps: 1 },
    });
    expect(scopeOf(stepScope)).not.toBeNull();
    streams.at(-1)!.frame({
      ...frame,
      seq: 3,
      kind: "done",
      done: { state: "expired", duration_ms: 10, steps: 1 },
    });
    await eventually(() => expect(ended()).toBe(2));
    expect(scopeOf(stepScope)).toBeNull();
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

test("a conversation left while a browser start is in flight ends the step's scope", async () => {
  const invoke = endingApp();
  try {
    await send("What is set up?", null);
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    let accept: ((v: unknown) => void) | undefined;
    call.mockImplementationOnce(
      () => new Promise((done) => (accept = done as (v: unknown) => void)) as never,
    );
    const sent = send("Do the plan step in my browser.", null, [], "ask", inBrowser);
    await eventually(() => expect(accept).toBeDefined());
    newConversation();
    accept!({
      turn_id: "t2",
      stream_url: "/assistant/conversations/c1/stream?turn=t2",
      after_seq: 0,
    });
    await sent;
    await eventually(() =>
      expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: stepScope }),
    );
    expect(scopeOf(stepScope)).toBeNull();
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// A TAB DRIVES ONLY THE STEP OF THE TURN IT FOLLOWS: a question that
// supersedes the parked step's turn and a conversation left each end its
// scope, while reading the same conversation again (a reload) keeps it.
// Mutation: end scopes only on a turn's own end and the parked turn's scope
// outlives it.
test("a browser step's scope ends when its turn is superseded or its conversation left, and survives a reload", async () => {
  const invoke = endingApp();
  const ended = () => invoke.mock.calls.filter((c) => c[0] === "browser.end").length;
  const transcript = {
    conversation: { id: "c1", title: "" },
    messages: [],
    steps: [],
    cards: [],
    open_turn: null,
    audit_reads: [],
    turns: [{ turn_id: "t1", state: "waiting_for_approval" }],
  } as never;
  try {
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    await send("Do the plan step in my browser.", null, [], "ask", inBrowser);
    call.mockResolvedValueOnce(transcript);
    await openConversation("c1");
    expect(ended()).toBe(0);
    expect(scopeOf(stepScope)).not.toBeNull();

    call.mockResolvedValueOnce({
      turn_id: "t2",
      stream_url: "/assistant/conversations/c1/stream?turn=t2",
      after_seq: 0,
    } as never);
    await send("Actually, what else is left?", null);
    await eventually(() => expect(ended()).toBe(1));
    expect(scopeOf(stepScope)).toBeNull();

    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    call.mockResolvedValueOnce({
      turn_id: "t3",
      stream_url: "/assistant/conversations/c1/stream?turn=t3",
      after_seq: 0,
    } as never);
    await send("Do the plan step in my browser.", null, [], "ask", inBrowser);
    newConversation();
    await eventually(() => expect(ended()).toBe(2));
    expect(scopeOf(stepScope)).toBeNull();
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

test("a transcript read again ends the scope of a turn that ended while nobody followed it", async () => {
  const invoke = endingApp();
  try {
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    await send("Do the plan step in my browser.", null, [], "ask", inBrowser);
    call.mockResolvedValueOnce({
      conversation: { id: "c1", title: "" },
      messages: [],
      steps: [],
      cards: [],
      open_turn: null,
      audit_reads: [],
      turns: [{ turn_id: "t1", state: "expired" }],
    } as never);
    await openConversation("c1");
    await eventually(() =>
      expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: stepScope }),
    );
    expect(scopeOf(stepScope)).toBeNull();
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

/** A frame of the turn `t1`, numbered `seq`. */
function t1Frame(seq: number, frame: Record<string, unknown>): AssistantNarrowFrame {
  return {
    v: 1,
    conversation_id: "c1",
    turn_id: "t1",
    at: "2026-10-25T09:00:42Z",
    seq,
    ...frame,
  } as unknown as AssistantNarrowFrame;
}

/** The browser call the turn parked on, carried by frame `seq`. */
const browserCall = (seq: number, id = "b1") =>
  t1Frame(seq, {
    kind: "action",
    action: {
      action_id: id,
      name: "browser.read",
      source_revision: stepScope,
      payload: { outline: true },
      confirm: "read",
    },
  });
/** Step `id` of `t1`, as a transcript or a snapshot holds it: `s1` waits on the call. */
const heldStep = (state: string, id = "s1", index = 1) => ({
  step_id: id,
  turn_id: "t1",
  index,
  tool: "browser_read",
  label: "Read the page",
  state,
  started_at: "2026-10-25T09:00:41Z",
});
const stepFrame = (seq: number, state: string, id = "s1", index = 1) =>
  t1Frame(seq, { kind: "step", step: heldStep(state, id, index) });
const parkedStatus = (seq: number) =>
  t1Frame(seq, { kind: "status", status: { state: "waiting_for_approval", steps_done: 1 } });
const parkedDone = (seq: number) =>
  t1Frame(seq, {
    kind: "done",
    done: { state: "waiting_for_approval", duration_ms: 10, steps: 1 },
  });
const snapshot = (seq: number, steps: unknown[]) =>
  t1Frame(seq, { kind: "snapshot", snapshot: { messages: [], steps, cards: [] } });

/** The conversation `c1` as a reload reads it: `t1` parked holding `steps`, its stream read after `afterSeq`. */
const parkedTranscript = (afterSeq: number, steps: unknown[]) =>
  ({
    conversation: { id: "c1", title: "" },
    messages: [
      {
        id: "m1",
        turn_id: "t1",
        role: "user",
        text: "Do the plan step in my browser.",
        created_at: "2026-10-25T09:00:40Z",
      },
    ],
    steps,
    cards: [],
    open_turn: {
      turn_id: "t1",
      state: "waiting_for_approval",
      stream_url: "/assistant/conversations/c1/stream?turn=t1",
      after_seq: afterSeq,
    },
    audit_reads: [],
    turns: [{ turn_id: "t1", state: "waiting_for_approval" }],
  }) as never;

/**
 * A browser step of `t1` in the app, its call carried by frame 7 after its
 * step `s1` waits, and noted as one nobody answered (as `takeBrowserAction`
 * does with a lost report), and the read the session opened to decide it.
 */
async function lostCall() {
  const invoke = endingApp();
  holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
  await send("Do the plan step in my browser.", null, [], "ask", inBrowser);
  vi.mocked(takeBrowserAction).mockImplementationOnce(async (_action, deps) => {
    noteUnconfirmed(stepScope, deps.turn.step);
    return true;
  });
  const parked = streams.at(-1)!;
  parked.frame(stepFrame(6, "waiting"));
  parked.frame(browserCall(7));
  await eventually(() => expect(streams.at(-1)).not.toBe(parked));
  const ended = () => invoke.mock.calls.filter((c) => c[0] === "browser.end").length;
  return { read: streams.at(-1)!, ended };
}

// THE CALL'S STEP MOVED ON SAYS THE ENGINE TOOK IT (ADR-0186): the engine
// settles the step only as it resumes the turn past the call, so the step
// leaving `waiting` on the turn's next read clears the note, and the step goes
// on in its scope, whatever that read says after (the next call, its own step
// waiting, parking the turn again), and a later read with nothing new
// settles nothing.
// Mutations: clear no note when the step moves on; hand the next call no step,
// or the old one. Either way the scope ends with the read, or the next call's
// note names a step no read decides.
test("a step's scope whose report nobody answered goes on once the turn's next read shows its call's step moved on", async () => {
  try {
    const { read, ended } = await lostCall();
    expect(unconfirmedOf("t1")).toEqual([{ scopeId: stepScope, step: "s1" }]);
    expect(read.lastEventId).toBe("t1.7");
    vi.mocked(takeBrowserAction).mockResolvedValueOnce(false);
    read.frame(stepFrame(8, "done"));
    read.frame(stepFrame(10, "waiting", "s2", 2));
    read.frame(browserCall(11, "b2"));
    read.frame(parkedStatus(12));
    read.frame(parkedDone(13));
    read.ended();
    expect(unconfirmedOf("t1")).toEqual([]);
    expect(scopeOf(stepScope)?.turn).toBe("t1");
    expect(takeBrowserAction).toHaveBeenLastCalledWith(
      expect.objectContaining({ action_id: "b2" }),
      expect.objectContaining({ turn: expect.objectContaining({ step: "s2" }) }),
    );

    reconnect();
    streams.at(-1)!.ended();
    expect(scopeOf(stepScope)).not.toBeNull();
    expect(ended()).toBe(0);
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// THE CALL'S STEP STILL WAITING SAYS THE ENGINE TOOK NOTHING: a parked turn's
// end is never told to this tab, so the scope ends once the read ends on the
// engine's word with the step still waiting. Its 204, a turn answered from
// the transcript (a snapshot holding the step waiting, then a parked done),
// and a reload's read replaying the call's own segment each end it; a read
// that gets no answer and reconnects does not, nor one that never shows the
// step (a snapshot cut without it).
// Mutations: end on reconnecting; ignore `ended`; end whatever the step's
// state, or read a snapshot's waiting step as moved on.
test("a step's scope whose report nobody answered ends once the turn's next read shows the turn where the call left it, and not while that read gets no answer", async () => {
  try {
    // THE ENGINE'S 204, after an outage.
    const first = await lostCall();
    first.read.state("reconnecting", Date.parse("2026-10-25T09:00:45Z"));
    expect(conversation().stream).toBe("reconnecting");
    expect(scopeOf(stepScope)).not.toBeNull();
    expect(first.ended()).toBe(0);
    first.read.ended();
    await eventually(() => expect(first.ended()).toBe(1));
    expect(scopeOf(stepScope)).toBeNull();
    delete window.crewletDesktop;
    sessionStorage.clear();
    resetSessionForTest();

    // ANSWERED FROM THE TRANSCRIPT: a snapshot, then the parked done.
    const second = await lostCall();
    second.read.frame(snapshot(8, [heldStep("waiting")]));
    second.read.frame(parkedDone(9));
    second.read.ended();
    await eventually(() => expect(second.ended()).toBe(1));
    expect(scopeOf(stepScope)).toBeNull();
    delete window.crewletDesktop;
    sessionStorage.clear();
    resetSessionForTest();

    // A SNAPSHOT CUT WITHOUT THE STEP says nothing of it.
    const cut = await lostCall();
    cut.read.frame(snapshot(8, []));
    cut.read.frame(parkedDone(9));
    cut.read.ended();
    expect(scopeOf(stepScope)).not.toBeNull();
    expect(unconfirmedOf("t1")).toEqual([{ scopeId: stepScope, step: "s1" }]);
    expect(cut.ended()).toBe(0);
    delete window.crewletDesktop;
    sessionStorage.clear();
    resetSessionForTest();

    // A RELOAD: the note is the tab's storage's, and the reload's read
    // replays the call's own segment from its start.
    const invoke = endingApp();
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    bindTurn(stepScope, "c1", "t1");
    noteUnconfirmed(stepScope, "s1");
    resetSessionForTest();
    call.mockResolvedValueOnce(parkedTranscript(0, [heldStep("waiting")]));
    await openConversation("c1");
    const reload = streams.at(-1)!;
    expect(reload.lastEventId).toBeUndefined();
    reload.frame(t1Frame(1, { kind: "status", status: { state: "thinking", steps_done: 0 } }));
    reload.frame(stepFrame(6, "waiting"));
    reload.frame(parkedStatus(8));
    reload.frame(parkedDone(9));
    expect(scopeOf(stepScope)).not.toBeNull();
    reload.ended();
    await eventually(() =>
      expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: stepScope }),
    );
    expect(scopeOf(stepScope)).toBeNull();
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// THE CALL'S STEP MOVED ON IS THE ENGINE HAVING TAKEN THE REPORT wherever the
// tab reads it, not only on a frame past the call: a read answered from the
// transcript (a snapshot holding the step settled, then the later park's
// done), and a reload whose transcript holds it settled, its read opening
// past the call and answered with nothing, keep the scope and clear the note.
// Mutations: end on the read's end whatever the step's state and decide
// nothing as the read opens, and the reload ends the scope the engine moved
// past; decide nothing as the read opens, and its note outlives the decision.
test("a step's scope whose report nobody answered goes on where the turn's read starts past its call or is answered from the transcript, once its step moved on", async () => {
  try {
    const { read, ended } = await lostCall();
    read.frame(snapshot(8, [heldStep("done"), heldStep("waiting", "s2", 2)]));
    read.frame(parkedDone(9));
    read.ended();
    expect(unconfirmedOf("t1")).toEqual([]);
    expect(scopeOf(stepScope)?.turn).toBe("t1");
    expect(ended()).toBe(0);
    delete window.crewletDesktop;
    sessionStorage.clear();
    resetSessionForTest();

    // A RELOAD AFTER THE ENGINE TOOK THE REPORT, resumed the turn and parked it
    // again on a later step: its transcript, and the read after its last frame.
    const invoke = endingApp();
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    bindTurn(stepScope, "c1", "t1");
    noteUnconfirmed(stepScope, "s1");
    resetSessionForTest();
    call.mockResolvedValueOnce(
      parkedTranscript(20, [heldStep("done"), heldStep("waiting", "s2", 2)]),
    );
    await openConversation("c1");
    const reload = streams.at(-1)!;
    expect(reload.lastEventId).toBe("t1.20");
    reload.ended();
    expect(unconfirmedOf("t1")).toEqual([]);
    expect(scopeOf(stepScope)?.turn).toBe("t1");
    expect(invoke).not.toHaveBeenCalledWith("browser.end", expect.anything());
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// A READ THE ENGINE REFUSES FOR GOOD is a turn this tab no longer follows, so
// the scope ends; a read the tab closes itself (another read of the turn
// replacing it) says nothing of the turn, and the read that replaces it
// decides. Mutations: ignore `stop`; end on the tab's own close.
test("a step's scope whose report nobody answered ends when the turn's read is refused, and not when the tab closes the read itself", async () => {
  try {
    const first = await lostCall();
    first.read.stop({
      code: "refused",
      error: new RestError(404, { error: "not_found" }, null, true),
    });
    await eventually(() => expect(first.ended()).toBe(1));
    expect(scopeOf(stepScope)).toBeNull();
    delete window.crewletDesktop;
    sessionStorage.clear();
    resetSessionForTest();

    const second = await lostCall();
    reconnect();
    expect(second.read.closed).toBe(true);
    expect(scopeOf(stepScope)).not.toBeNull();
    expect(second.ended()).toBe(0);
    streams.at(-1)!.ended();
    await eventually(() => expect(second.ended()).toBe(1));
    expect(scopeOf(stepScope)).toBeNull();
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

/** A conversation another tab can tell of: its id is a UUID. */
const told = "0193a5c0-0000-7000-8000-00000000c0c1";

/** A frame of `told`'s turn `t1`, numbered `seq`. */
const toldFrame = (seq: number, frame: AssistantNarrowFrame) =>
  ({ ...frame, conversation_id: told, seq }) as AssistantNarrowFrame;

/** `told` as its transcript reads, `t1` parked holding `steps`, its stream read after `afterSeq`. */
const toldTranscript = (afterSeq: number, steps: unknown[]) =>
  ({
    ...(parkedTranscript(afterSeq, steps) as object),
    conversation: { id: told, title: "" },
    open_turn: {
      turn_id: "t1",
      state: "waiting_for_approval",
      stream_url: `/assistant/conversations/${told}/stream?turn=t1`,
      after_seq: afterSeq,
    },
  }) as never;

/**
 * `told` open on its parked turn, the browser call of `t1` (its step `s1`)
 * taken by a runner held until `settle` answers, and this tab's read of the
 * call's segment over. `settle(true)` notes the call as one nobody answered.
 */
async function callHeld(kind: "browser" | "page" = "browser") {
  const invoke = endingApp();
  holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
  bindTurn(stepScope, told, "t1");
  call.mockResolvedValueOnce(toldTranscript(5, []));
  await openConversation(told);
  let settle!: (lost: boolean) => void;
  const held = new Promise<boolean>((done) => (settle = done));
  if (kind === "browser") {
    vi.mocked(takeBrowserAction).mockImplementationOnce(async (_action, deps) => {
      if (await held) noteUnconfirmed(stepScope, deps.turn.step);
      return true;
    });
  } else {
    vi.mocked(takeAction).mockImplementationOnce(async () => {
      await held;
      return true;
    });
  }
  const first = streams.at(-1)!;
  first.frame(toldFrame(6, stepFrame(6, "waiting")));
  first.frame(
    toldFrame(
      7,
      kind === "browser"
        ? browserCall(7)
        : t1Frame(7, {
            kind: "action",
            action: {
              action_id: "a1",
              name: "work.filter.apply",
              source_revision: "worklet-tasks@1",
              payload: { assignee: "engineer" },
              confirm: "read",
            },
          }),
    ),
  );
  first.frame(toldFrame(8, parkedStatus(8)));
  first.frame(toldFrame(9, parkedDone(9)));
  first.ended();
  first.state("closed", null);
  const ended = () => invoke.mock.calls.filter((c) => c[0] === "browser.end").length;
  return { settle, ended };
}

/**
 * Once the session has handled what its last call of `runner` answered: its
 * own continuation was registered on that answer before this one.
 */
async function settled(runner: unknown): Promise<void> {
  await vi.mocked(runner as () => Promise<unknown>).mock.results.at(-1)!.value;
}

/** Another tab of this browser telling that `told` moved, or was deleted. */
function anotherTab(kind: "moved" | "deleted"): void {
  const tab = new BroadcastChannel("crewlet-assistant-conversations");
  tab.postMessage(
    kind === "moved" ? { kind, conversation: told, turn: "t1" } : { kind, conversation: told },
  );
  tab.close();
}

// A CONVERSATION READ AGAIN DURING A BROWSER CALL IS STILL FOLLOWED: another
// tab's word that the park moved re-reads it here, and the person may open it
// again, while the call runs; the turn the call's report resumed is read
// again after it all the same, and a report nobody answered is that read's to
// decide, not ended at once. A read of the conversation still opening decides
// it once it opens.
// Mutations: read the turn again only in the generation the call came in, and
// the resumed turn goes unread while a lost report's scope ends with no read;
// end the noted scopes wherever the turn's read cannot open yet.
test("a tab that reads its conversation again during a browser call reads the turn after it, and that read decides a report nobody answered", async () => {
  try {
    // ANOTHER TAB'S WORD, then a report nobody answered.
    const lost = await callHeld();
    call.mockResolvedValueOnce(toldTranscript(9, [heldStep("waiting")]));
    let before = streams.length;
    anotherTab("moved");
    await eventually(() => expect(streams.length).toBe(before + 1));
    streams.at(-1)!.ended();
    before = streams.length;
    lost.settle(true);
    await eventually(() => expect(streams.length).toBe(before + 1));
    const decides = streams.at(-1)!;
    expect(decides.url).toContain("turn=t1");
    expect(decides.lastEventId).toBe("t1.9");
    expect(lost.ended()).toBe(0);
    expect(unconfirmedOf("t1")).toEqual([{ scopeId: stepScope, step: "s1" }]);
    decides.ended();
    await eventually(() => expect(lost.ended()).toBe(1));
    expect(scopeOf(stepScope)).toBeNull();
    delete window.crewletDesktop;
    sessionStorage.clear();
    resetSessionForTest();

    // ANOTHER TAB'S WORD, then a report answered: the resumed turn is read.
    const answered = await callHeld();
    call.mockResolvedValueOnce(toldTranscript(9, [heldStep("waiting")]));
    before = streams.length;
    anotherTab("moved");
    await eventually(() => expect(streams.length).toBe(before + 1));
    streams.at(-1)!.ended();
    before = streams.length;
    answered.settle(false);
    await eventually(() => expect(streams.length).toBe(before + 1));
    expect(streams.at(-1)!.lastEventId).toBe("t1.9");
    delete window.crewletDesktop;
    sessionStorage.clear();
    resetSessionForTest();

    // THE PERSON OPENS IT AGAIN, and the report is lost while it opens.
    const reopened = await callHeld();
    let read!: (t: unknown) => void;
    call.mockImplementationOnce(() => new Promise((done) => (read = done)) as never);
    const opening = openConversation(told);
    reopened.settle(true);
    await settled(takeBrowserAction);
    expect(scopeOf(stepScope)).not.toBeNull();
    expect(reopened.ended()).toBe(0);
    read(toldTranscript(9, [heldStep("waiting")]));
    await opening;
    expect(unconfirmedOf("t1")).toEqual([{ scopeId: stepScope, step: "s1" }]);
    expect(reopened.ended()).toBe(0);
    streams.at(-1)!.ended();
    await eventually(() => expect(reopened.ended()).toBe(1));
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// A REPORT NOBODY ANSWERED ON A TURN THIS TAB FOLLOWS NO MORE ends at once: a
// question sent past the parked turn is on its way when the report settles,
// so no read of the turn opens, and none would decide the note. Mutation:
// read the turn again where the tab can and end nothing where it cannot, and
// the scope outlives a turn nobody here reads.
test("a step's scope whose report nobody answered ends at once where the tab reads its turn no more", async () => {
  const invoke = endingApp();
  try {
    holdScope({ scopeId: stepScope, kind: "app_store_connect", upload: null });
    await send("Do the plan step in my browser.", null, [], "ask", inBrowser);
    let settle!: () => void;
    const held = new Promise<void>((done) => (settle = done));
    vi.mocked(takeBrowserAction).mockImplementationOnce(async (_action, deps) => {
      await held;
      noteUnconfirmed(stepScope, deps.turn.step);
      return true;
    });
    const parked = streams.at(-1)!;
    parked.frame(stepFrame(6, "waiting"));
    parked.frame(browserCall(7));
    parked.frame(parkedStatus(8));
    parked.frame(parkedDone(9));
    call.mockImplementationOnce(() => new Promise(() => {}) as never);
    void send("Actually, what else is left?", null);
    expect(conversation().turns.at(-1)?.phase).toBe("sending");
    const before = streams.length;
    settle();
    await settled(takeBrowserAction);
    expect(streams.length).toBe(before);
    expect(invoke).toHaveBeenCalledWith("browser.end", { scopeId: stepScope });
    expect(scopeOf(stepScope)).toBeNull();
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// A PAGE ACTION'S REPORT RESUMES THE TURN, which this tab reads again from
// where it was even where another tab's word re-read the conversation while
// the page applied it. Mutation: read it again only in the generation the
// action came in, and the resumed turn goes unread.
test("after a page action this tab applied, the turn is read again though the conversation was read again meanwhile", async () => {
  try {
    const page = await callHeld("page");
    call.mockResolvedValueOnce(toldTranscript(9, []));
    let before = streams.length;
    anotherTab("moved");
    await eventually(() => expect(streams.length).toBe(before + 1));
    streams.at(-1)!.ended();
    before = streams.length;
    page.settle(false);
    await eventually(() => expect(streams.length).toBe(before + 1));
    expect(streams.at(-1)!.lastEventId).toBe("t1.9");
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// A CONVERSATION DELETED IN ANOTHER TAB HAS NO TURN TO FOLLOW: a call that
// settles after it is gone dials nothing, though the deleted view still draws
// the turn. Mutation: follow any open turn the view draws, and the tab dials
// a stream the engine refuses for a conversation that is gone.
test("a browser call that settles after another tab deleted its conversation reads nothing", async () => {
  try {
    const gone = await callHeld();
    anotherTab("deleted");
    await eventually(() => expect(conversation().deleted).toBe(true));
    const before = streams.length;
    gone.settle(false);
    await settled(takeBrowserAction);
    expect(streams.length).toBe(before);
  } finally {
    delete window.crewletDesktop;
    sessionStorage.clear();
  }
});

// A PLAN READS ITSELF AGAIN WHEN A TURN ENDS: the turn may have found a step's
// change already so. Mutation: tell the listeners on any frame, or on none.
test("a turn that ends tells a plan to read itself again, and no other frame does", async () => {
  await send("Set EXPERIMENT_FLAG for acme/web's deploy", null);
  const heard = vi.fn();
  const stop = onTurnDone(heard);
  const frame = { v: 1, conversation_id: "c1", turn_id: "t1", at: "2026-10-25T09:00:42Z" };
  try {
    streams[0]!.frame({
      ...frame,
      seq: 1,
      kind: "status",
      status: { state: "working", steps_done: 0 },
    });
    expect(heard).not.toHaveBeenCalled();
    streams[0]!.frame({
      ...frame,
      seq: 2,
      kind: "done",
      done: { state: "completed", duration_ms: 10, steps: 1 },
    });
  } finally {
    stop();
  }
  expect(heard).toHaveBeenCalledOnce();
});

test("a stale approval reads the turn again, which the engine resumed with that result", async () => {
  await send("Move FAIR-3 to in progress", null);
  expect(streams).toHaveLength(1);
  refuseApproval.error = new RestError(409, { error: "proposal_stale" }, null, true);
  try {
    await approve(proposal);
  } finally {
    refuseApproval.error = null;
  }
  expect(streams).toHaveLength(2);
  expect(streams[1]!.url).toBe("/assistant/conversations/c1/stream?turn=t1");
});

// A GATEWAY'S REFUSAL OF AN APPROVAL NAMES NO STATE OF THE CARD'S: its body's
// code is not the engine's (`RestError.unanswered`), so the card keeps its state
// and the approval is said unconfirmed, as one nobody answered is.
// Mutation: read the code whoever wrote the answer, and the card is expired.
test("a gateway's refusal of an approval leaves the card's state, and says it unconfirmed", async () => {
  await send("Rename the task", null);
  streams[0]!.frame({
    v: 1,
    conversation_id: "c1",
    turn_id: "t1",
    seq: 1,
    at: "2026-10-25T09:00:41Z",
    kind: "card",
    card: {
      card_id: "card-1",
      message_id: "m1",
      card: { type: "proposal", proposal: { ...proposal, state: "pending", changes: [] } },
    },
  } as unknown as AssistantNarrowFrame);
  refuseApproval.error = new RestError(409, { error: "proposal_expired" });
  try {
    await approve(proposal);
  } finally {
    refuseApproval.error = null;
  }
  const turn = conversation().turns.at(-1)!;
  const card = turn.cards.find((c) => c.card.type === "proposal")!.card as {
    proposal: AssistantProposalCard;
  };
  expect(card.proposal.state).toBe("pending");
  expect(turn.proposals["p1"]?.refusal?.sentence).toBe(
    "Could not confirm the approval. It may have landed.",
  );
});

test("an approval carries the screen it was made from, which the resumed turn runs on", async () => {
  const { setFramePage, resetPageContextForTest } = await import("../context.ts");
  setFramePage({
    screen: "brand-setup",
    title: "Brand › Set up",
    path: ["brand", "setup"],
    params: {},
    query: {},
  });
  try {
    await approve(proposal);
    const sent = call.mock.calls.find(
      ([route]) => route === "POST /assistant/proposals/{id}/approve",
    );
    expect(sent?.[1]).toMatchObject({
      digest: proposal.digest,
      page_context: { screen: "brand-setup" },
    });
  } finally {
    resetPageContextForTest();
  }
});

test("with no screen published, an approval carries none", async () => {
  await approve(proposal);
  const sent = call.mock.calls.find(
    ([route]) => route === "POST /assistant/proposals/{id}/approve",
  );
  expect(sent?.[1]).not.toHaveProperty("page_context");
});

test("a refused question is said in the engine's words wherever a fixed one could contradict it", () => {
  // THE ASSISTANT'S OWN REASON carries no Retry-After, and its sentence says
  // waiting won't help: no fixed "try again in a moment" is drawn over it.
  const own = sendRefusalOf(
    new RestError(
      503,
      {
        error: "assistant_unavailable",
        message: "The assistant can't answer here, and waiting won't change that.",
      },
      null,
      true,
    ),
  );
  expect(own).toMatchObject({
    sentence: "The assistant can't answer here, and waiting won't change that.",
    retryAfterSeconds: null,
  });

  // A CONDITION OF THE NODE is told in the engine's words for the person, in
  // step with its wait.
  const full =
    "There's no room left to save this kind of change. An administrator needs to make room for it.";
  expect(
    sendRefusalOf(
      new RestError(
        503,
        {
          error: "unavailable",
          message: "This can't be done here, and waiting won't change that.",
          detail: full,
        },
        null,
        true,
      ),
    ),
  ).toMatchObject({ sentence: full, retryAfterSeconds: null });
  const behind =
    "The node handling this change hasn't caught up with the latest changes yet. Try again in a moment.";
  expect(
    sendRefusalOf(
      new RestError(
        503,
        {
          error: "unavailable",
          message: "Can't answer right now. Try again in a moment, or ask another node.",
          detail: behind,
        },
        2,
        true,
      ),
    ),
  ).toMatchObject({ sentence: behind, retryAfterSeconds: 2 });

  // A QUESTION WHOSE OUTCOME IS UNKNOWN keeps the code's sentence: its detail
  // is written for a program, which sends the same key again.
  expect(
    sendRefusalOf(
      new RestError(
        503,
        {
          error: "unavailable",
          message: "Can't answer right now. Try again in a moment, or ask another node.",
          detail: "Send it again with the same Idempotency-Key.",
          outcome: "unknown",
          op_id: "op-1",
        },
        2,
        true,
      ),
    ).sentence,
  ).toBe("Can't answer right now. Try again in a moment, or ask another node.");
});

// A QUESTION MAY HAVE LANDED unless a refusal of the engine's said nothing was
// done: no answer came back, one the engine did not write, or the engine said
// it cannot tell. A read is then the question's to draw. Mutations: read it
// off the code alone, or off whether the engine wrote the answer, and this
// fails.
test.each([
  {
    said: "a refusal of the engine's",
    status: 429,
    body: { error: "assistant_busy" },
    marked: true,
    unknown: false,
  },
  {
    said: "a condition the engine names",
    status: 503,
    body: { error: "unavailable" },
    marked: true,
    unknown: false,
  },
  { said: "no answer", status: 0, body: {}, marked: false, unknown: true },
  {
    said: "a gateway's answer",
    status: 502,
    body: { error: "unavailable" },
    marked: false,
    unknown: true,
  },
  {
    said: "the engine unable to tell",
    status: 503,
    body: { error: "unavailable", outcome: "unknown", op_id: "op-1" },
    marked: true,
    unknown: true,
  },
])(
  "a question answered with $said may have landed: $unknown",
  ({ status, body, marked, unknown }) => {
    expect(sendRefusalOf(new RestError(status, body, 2, marked)).unknown).toBe(unknown);
  },
);

// WHAT CAME BACK UNDER THE ENGINE'S MARK AND COULD NOT BE READ reached it: a
// conversation it could not open is said in the reader's own sentence, never
// as Crewlet unreached, and one without the mark still as unreached.
// Mutation: say every answer the engine did not write as unreached, and the
// marked one reads "Crewlet could not be reached."
test("a conversation read cut short under the engine's mark is said as unread", async () => {
  const cut = (headers: Record<string, string>) =>
    readRefusal(
      new Response('{"error":"not_fou', {
        status: 404,
        headers: { ...headers, "Content-Type": "application/json" },
      }),
    );
  expect(openFailure(await cut(ENGINE_HEADERS))).toEqual({
    missing: false,
    sentence: "A 404 came back but could not be read, so nothing here knows what it said.",
  });
  expect(openFailure(await cut({}))).toEqual({
    missing: false,
    sentence: "Crewlet could not be reached. Check your connection.",
  });
});

// AN ANSWER THE ENGINE DID NOT WRITE IS NO WORD OF ITS (`RestError.unanswered`):
// a gateway's JSON and headers name no code, wait, hint or remedy of the
// engine's, so nothing counts a gateway's month down, holds the box, asks for
// access or says a conversation is gone on them.
// Mutations: read the wait, or the code, whoever wrote the answer, and the
// gateway's month is "30d" on a question limit; read a 404 as the engine's
// whoever wrote it, and the conversation is said gone, or missing.
test("a gateway's answer to a question names no wait, code or conversation gone", async () => {
  const month = 30 * 24 * 60 * 60;
  expect(
    sendRefusalOf(new RestError(429, { error: "assistant_busy", message: "Slow down." }, month)),
  ).toEqual({
    code: "",
    sentence: "The question could not be sent. Check your connection and try again.",
    hint: null,
    retryAfterSeconds: null,
    remedy: null,
    unknown: true,
  });
  expect(sendRefusalOf(new RestError(429, { error: "assistant_busy" }, 30, true))).toMatchObject({
    code: "assistant_busy",
    retryAfterSeconds: 30,
  });
  expect(openFailure(new RestError(404, { error: "not_found" }))).toEqual({
    missing: false,
    sentence: "Crewlet could not be reached. Check your connection.",
  });
  expect(openFailure(new RestError(404, { error: "not_found" }, null, true)).missing).toBe(true);

  await send("Who spent most this week?", null);
  call.mockImplementationOnce(async () => {
    throw new RestError(404, { error: "not_found" });
  });
  // THE READ A QUESTION THAT MAY HAVE LANDED IS MADE FOR (`reread.test.ts`),
  // holding no turn in its words.
  call.mockImplementationOnce(async () => ({
    conversation: { id: "c1", title: "" },
    messages: [
      {
        id: "m1",
        turn_id: "t1",
        role: "user",
        text: "Who spent most this week?",
        created_at: "2026-10-24T09:41:00Z",
      },
    ],
    steps: [],
    cards: [],
    open_turn: null,
    audit_reads: [],
    turns: [{ turn_id: "t1", state: "completed" }],
  }));
  await send("And last week?", null);
  expect(call).toHaveBeenLastCalledWith("GET /assistant/conversations/{id}", null, { id: "c1" });
  expect(conversation().deleted).toBe(false);
  expect(conversation().turns.at(-1)?.refusal?.sentence).toBe(
    "The question could not be sent. Check your connection and try again.",
  );
});

test("a decision a condition of the node refused is said in the engine's words for it", () => {
  // THE CONDITION'S OWN WORDS on the card, which say who clears it: the code's
  // fixed sentence asked for a wait whatever the condition was.
  const full =
    "There's no room left to save this kind of change. An administrator needs to make room for it.";
  expect(
    decisionFailure(
      new RestError(
        503,
        {
          error: "unavailable",
          message: "This can't be done here, and waiting won't change that.",
          detail: full,
        },
        null,
        true,
      ),
    ),
  ).toEqual({ refusal: { sentence: full, hint: null }, unknown: false });

  // A DECISION NOBODY CAN CONFIRM is still the card's unknown, approved again
  // under the same key.
  expect(
    decisionFailure(
      new RestError(
        503,
        {
          error: "unavailable",
          message: "Can't answer right now. Try again in a moment, or ask another node.",
          detail: "Couldn't confirm this change was saved.",
          outcome: "unknown",
          op_id: "op-1",
        },
        2,
        true,
      ),
    ).unknown,
  ).toBe(true);
});

test("a Delete a condition of the node refused is said in the engine's words for it", () => {
  const full =
    "There's no room left to save this kind of change. An administrator needs to make room for it.";
  expect(
    deleteRefusal(
      new RestError(
        503,
        {
          error: "unavailable",
          message: "This can't be done here, and waiting won't change that.",
          detail: full,
        },
        null,
        true,
      ),
    ),
  ).toBe(`The conversation could not be deleted. ${full}`);
  expect(deleteRefusal(new Error("offline"))).toBe(
    "The conversation could not be deleted. Try again from Conversations.",
  );
});

// A GATEWAY'S 503 IS NO CONDITION OF THE NODE: its JSON names a code and a
// detail of its own (`RestError.unanswered`), so a refused Delete says where
// to try again, never the gateway's words as the node's.
// Mutation: read a condition off any answer, and the gateway's detail is said.
test("a Delete a gateway answered is not said in the gateway's words", () => {
  expect(
    deleteRefusal(
      new RestError(503, { error: "unavailable", detail: "Upstream overloaded, retry later" }),
    ),
  ).toBe("The conversation could not be deleted. Try again from Conversations.");
});

// A STREAM THE PROTOCOL MOVED PAST IS THE ENGINE'S WORD ALONE: a gateway's JSON
// naming the code is a refused stream, and the drawer offers no reload over it.
// Mutation: read the code whoever wrote the answer, and the gateway's JSON asks
// for a reload.
test("a gateway's stream refusal naming the protocol's code is no protocol mismatch", async () => {
  await send("What changed today?", null);
  const named = { error: "assistant_protocol_mismatch", detail: "upgrade" };
  streams[0]!.stop({ code: "refused", error: new RestError(426, named) });
  expect(conversation().fault).toBe("refused");
  resetSessionForTest();
  await send("What changed today?", null);
  streams[1]!.stop({ code: "refused", error: new RestError(426, named, null, true) });
  expect(conversation().fault).toBe("protocol_mismatch");
});

/** The frames of a stream the engine's own route wrote, as the client parses them. */
function routeFrames(fixture: string): AssistantNarrowFrame[] {
  const frames: AssistantNarrowFrame[] = [];
  const parser = createAssistantStreamParser({
    frame: (f) => frames.push(f),
    fault: (f) => {
      throw new Error(`the route's fixture does not parse: ${JSON.stringify(f)}`);
    },
  });
  parser.push(
    readFileSync(join(repoRoot(), "internal/api/assistantapi/testdata", fixture), "utf8"),
  );
  return frames;
}

// A WRITE THE ASSISTANT MADE MOVES THE PAGE BEHIND THE DRAWER: the engine's
// own invalidation, as its route writes it, raises the tab's floor for the
// domain it names and asks every live question again. The engine named the
// stream (`CREWLET_TRACKER_LOG`) where the floors are kept by domain, so no
// assistant write ever moved a screen. Mutation: key the floor by anything
// but the frame's domain, or name no questions, and this fails.
test("the engine's invalidation raises the floor it names and asks every question again", async () => {
  const invalidation = routeFrames("write_turn.sse").find(
    (f): f is AssistantFrameOf<"action"> =>
      f.kind === "action" && f.action.name === "context.invalidate",
  )!;
  expect(invalidation).toBeDefined();
  await send("File a task to rotate the keys", null);
  const heard: [string | null, readonly string[]][] = [];
  const stop = floors.onWritten((domain, refreshes) => heard.push([domain, refreshes]));
  try {
    streams[0]!.frame({ ...invalidation, turn_id: "t1" });
    // A write whose answer named no position still asks again, with no floor.
    streams[0]!.frame({
      ...invalidation,
      turn_id: "t1",
      seq: invalidation.seq + 1,
      action: { ...invalidation.action, invalidate: { domain: "", position: "" } },
    });
  } finally {
    stop();
  }
  expect(heard).toEqual([
    ["tracker", [EVERY_QUESTION]],
    [null, [EVERY_QUESTION]],
  ]);
  expect(floors.floor("tracker")).toBe(invalidation.action.invalidate?.position);
});

// A QUESTION FROM THE DESKTOP APP SAYS SO, which changes the engine's words
// about a plan step's browser button and never the turn's tools; one from a
// plain browser, and a browser step's own request, do not. Mutation: send the
// hint everywhere, or nowhere, and this fails.
test("a question asked in the desktop app carries the desktop hint, and only there", async () => {
  const body = () =>
    call.mock.calls.findLast(
      ([route]) => route === "POST /assistant/conversations/{id}/turns",
    )![1] as {
      desktop_browser?: boolean;
      browser?: unknown;
    };
  await send("what should I do now?", null);
  expect(body().desktop_browser).toBeUndefined();
  resetSessionForTest();
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["browser.begin", "browser.end"],
    permission: vi.fn(),
    invoke: vi.fn(async () => ({ ended: true })) as never,
    on: vi.fn(() => () => {}) as never,
  };
  try {
    await send("can you do it in my browser?", null);
    expect(body().desktop_browser).toBe(true);
    resetSessionForTest();
    await send("", null, [], "ask", inBrowser);
    expect(body().desktop_browser).toBeUndefined();
    expect(body().browser).toEqual(inBrowser.request);
  } finally {
    delete window.crewletDesktop;
  }
});

// THE MODEL NEVER RECEIVES THE KEY (ADR-0186): a question asked while the
// desktop app holds a key a plan step downloaded, its text in this tab's
// memory, tells the engine only which step it is held for and until when,
// never its bytes nor its file name. Mutation: report the routed file whole,
// and the key and its name travel in the request a model is asked from.
test("a question asked while the app holds a downloaded key carries neither the key nor its name", async () => {
  const { routeFile } = await import("~/test/desktopApp.ts");
  const { resetHandoffForTest } = await import("~/lib/desktop/handoff.ts");
  try {
    await send("What is set up?", null);
    routeFile(
      {
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        conversation: "c1",
        plan: "0193a5c0-0000-7000-8000-00000000a001",
        step: "hand-in",
        name: "AuthKey_TESTKEY001.p8",
      },
      "-----BEGIN PRIVATE KEY-----MIGTAgEAMBMG-----END PRIVATE KEY-----",
    );
    call.mockClear();
    await send("please save the key for me", null);
    const asked = call.mock.calls.find(([r]) => r === "POST /assistant/conversations/{id}/turns");
    const body = JSON.stringify(asked?.[1]);
    expect(body).toContain('"held_files"');
    expect(body).toContain('"step":"hand-in"');
    expect(body).not.toContain("BEGIN PRIVATE KEY");
    expect(body).not.toContain("AuthKey_TESTKEY001");
  } finally {
    resetHandoffForTest();
  }
});

// THE BROWSER GOES WITH THE PERSON'S OWN QUESTION ONLY (ADR-0187): its site in
// front, and the page where they added it; a question the dashboard asks for
// itself names nothing of it. The tab calls are offered where the app takes
// them, and a brief names no tabs. Mutation: send the context with every
// question, or offer tabs to a brief, and this fails.
test("a person's own question carries the browser in front, and nothing the dashboard sends does", async () => {
  const { noteFront, resetFrontForTest } = await import("~/lib/desktop/front.ts");
  type Body = {
    browser_context?: unknown;
    desktop_use_tab?: boolean;
    desktop_tabs?: boolean;
  };
  const turns = () =>
    call.mock.calls
      .filter(([route]) => route === "POST /assistant/conversations/{id}/turns")
      .map(([, body]) => body as Body);
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["browser.read", "browser.useTab", "browser.tabs", "browser.end"],
    permission: vi.fn(),
    invoke: vi.fn(async () => ({
      snapshotId: "s",
      url: "https://docs.example.com/a?token=abc",
      title: "Docs",
      viewport: { width: 1, height: 1 },
      selection: "picked",
    })) as never,
    on: vi.fn(() => () => {}) as never,
  };
  noteFront({
    open: true,
    url: "https://docs.example.com/a",
    title: "Docs",
    scopeId: null,
    tabId: "tab-1",
  });
  try {
    expect(
      ask({
        text: "check this page",
        page: null,
        attachments: [],
        browserPage: "docs.example.com",
      }),
    ).toBe("sent");
    await eventually(() => expect(turns()).toHaveLength(1));
    expect(turns()[0]).toMatchObject({
      desktop_use_tab: true,
      desktop_tabs: true,
      browser_context: {
        open: true,
        site: "docs.example.com",
        page: { url: "https://docs.example.com/a", title: "Docs", selection: "picked" },
      },
    });
    expect(window.crewletDesktop.invoke).toHaveBeenCalledWith("browser.read", {
      outline: false,
      selection: true,
      tabId: "tab-1",
    });
    resetSessionForTest();
    call.mockClear();
    ask({ text: "and now?", page: null, attachments: [], browserPage: null });
    await eventually(() => expect(turns()).toHaveLength(1));
    expect(turns()[0]!.browser_context).toEqual({ open: true, site: "docs.example.com" });
    resetSessionForTest();
    call.mockClear();
    await send("what is set up?", null);
    await send("", null, [], "ask", inBrowser);
    await send("", null, [], "brief");
    const [itself, step, brief] = turns();
    for (const body of [itself, step, brief]) expect(body!.browser_context).toBeUndefined();
    expect(step!.desktop_use_tab).toBeUndefined();
    expect(brief!.desktop_tabs).toBeUndefined();
  } finally {
    resetFrontForTest();
    delete window.crewletDesktop;
  }
});
