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

const { call, openTurnStream, streams, refuseApproval } = vi.hoisted(() => {
  const streams: { url: string; lastEventId?: string; frame: (f: unknown) => void }[] = [];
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
        handlers: { frame: (f: unknown) => void },
        options: { lastEventId?: string } = {},
      ) => {
        streams.push({ url, lastEventId: options.lastEventId, frame: handlers.frame });
        return { close: () => {} };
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
  stop,
  deleteRefusal,
  decisionFailure,
  newConversation,
  onTurnDone,
  openConversation,
  send,
  sendRefusalOf,
  resetSessionForTest,
} = await import("./session.ts");
const { RestError } = await import("~/protocol/rest.ts");
const { takeAction } = await import("./pageActions.ts");
const { takeBrowserAction } = await import("./browserActions.ts");
const { holdScope, scopeOf } = await import("~/lib/desktop/scopes.ts");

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
  refuseApproval.error = new RestError(409, { error: "proposal_stale" });
  try {
    await approve(proposal);
  } finally {
    refuseApproval.error = null;
  }
  expect(streams).toHaveLength(2);
  expect(streams[1]!.url).toBe("/assistant/conversations/c1/stream?turn=t1");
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
