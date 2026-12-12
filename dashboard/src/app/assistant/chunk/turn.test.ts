// @vitest-environment node

/**
 * The turn's state machine, row by row.
 *
 * EVERY ROW OF THE TABLE IN `turn.ts` IS A CASE HERE, driven through [reduce]
 * alone: a frame or a gesture in, a phase out. The drawer draws whatever the
 * state says, so a row that moves the wrong way is a drawer that says the
 * wrong thing, and these cases are where that is caught.
 *
 * AND THE ENGINE'S OWN STREAM, replayed: the golden every Go encoder test
 * writes (`internal/assistant/wire/testdata/frames.sse`) is parsed by the
 * client's parser and reduced here, so a frame the engine starts writing
 * differently moves these cases rather than a fixture typed to agree.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, test } from "vitest";

import { repoRoot } from "~/test/engineFiles.ts";
import {
  ASSISTANT_PLAN_ASK_QUESTIONS,
  type AssistantCardEvent,
  type AssistantEventKind,
  type AssistantFileRef,
  type AssistantFrame,
  type AssistantProposalCard,
  type AssistantTurnAsked,
  type AssistantTurnBrowser,
} from "~/contract/assistant.ts";
import {
  createAssistantStreamParser,
  type AssistantNarrowFrame,
} from "~/protocol/assistantWire.ts";
import {
  EMPTY,
  activityOf,
  openTurn,
  reduce,
  type ConversationView,
  type SendRefusal,
  type TurnEvent,
  type TurnPhase,
} from "./turn.ts";

const TURN = "11111111-1111-4111-8111-111111111111";
const CONV = "22222222-2222-4222-8222-222222222222";

/** A frame of `kind` at `seq` on the test turn, its payload under its kind. */
function frame<K extends AssistantEventKind>(
  kind: K,
  seq: number,
  payload: NonNullable<AssistantFrame[K]>,
): TurnEvent {
  return {
    type: "frame",
    frame: {
      v: 1,
      conversation_id: CONV,
      turn_id: TURN,
      seq,
      at: "2026-10-24T09:41:00Z",
      kind,
      [kind]: payload,
    } as unknown as AssistantNarrowFrame,
  };
}

const STEP = {
  step_id: "33333333-3333-4333-8333-333333333333",
  index: 1,
  tool: "get_spend",
  label: "Read token spend by agent",
  request: { method: "GET", route: "/tokens/breakdown" },
  started_at: "2026-10-24T09:41:00Z",
} as const;

function proposal(state: AssistantProposalCard["state"], scope: "page" | "server" = "server") {
  return {
    card_id: "44444444-4444-4444-8444-444444444444",
    message_id: "55555555-5555-4555-8555-555555555555",
    card: {
      type: "proposal",
      proposal: {
        proposal_id: "66666666-6666-4666-8666-666666666666",
        scope,
        tool: "create_work_item",
        title: "Create task",
        changes: [],
        digest: `sha256:${"a".repeat(64)}`,
        expires_at: "2026-10-24T10:41:00Z",
        state,
        source_revision: "worklet-tasks@00000001",
        approve_label: "Create task",
      },
    },
  } satisfies AssistantCardEvent;
}

const PROPOSAL_ID = "66666666-6666-4666-8666-666666666666";

/** A conversation after `events`, from the home. */
function after(...events: TurnEvent[]): ConversationView {
  return events.reduce(reduce, EMPTY);
}

/** The turn under test is sent and accepted: `thinking`. */
const SENT: TurnEvent[] = [
  {
    type: "send",
    key: "k1",
    text: "Who spent most?",
    page: null,
    attachments: [],
    mode: "ask",
    at: "2026-10-24T09:41:00Z",
  },
  { type: "accepted", key: "k1", turnId: TURN, afterSeq: 0 },
];

function phase(view: ConversationView): TurnPhase {
  return view.turns.at(-1)!.phase;
}

describe("one row per move of the state machine", () => {
  test("Send: a question is sending until the engine accepts it", () => {
    const view = after(SENT[0]!);
    expect(phase(view)).toBe("sending");
    expect(view.turns[0]!.id).toBe("");
    expect(activityOf(view)).toBe("working");
  });

  test("202: accepted, the turn is thinking under the engine's turn id", () => {
    const view = after(...SENT);
    expect(phase(view)).toBe("thinking");
    expect(view.turns[0]!.id).toBe(TURN);
  });

  test("a refused send is refused, with the engine's words, and ends the turn", () => {
    const view = after(SENT[0]!, {
      type: "refused",
      key: "k1",
      refusal: {
        code: "assistant_busy",
        sentence: "Question limit reached.",
        hint: null,
        retryAfterSeconds: 30,
        remedy: null,
        unknown: false,
      },
    });
    expect(phase(view)).toBe("refused");
    expect(view.turns[0]!.refusal?.retryAfterSeconds).toBe(30);
    expect(openTurn(view)).toBeNull();
  });

  // A REFUSAL IS NO TURN: drawn after an answer still running, it never hides
  // it, so the answer keeps its Stop and nothing waiting for it is sent into it.
  test("a send refused while an answer runs leaves that answer open", () => {
    const view = after(...SENT, { ...SENT[0]!, key: "k2" } as TurnEvent, {
      type: "refused",
      key: "k2",
      refusal: {
        code: "assistant_turn_running",
        sentence: "An answer is still running in this conversation. Wait for it to finish.",
        hint: null,
        retryAfterSeconds: null,
        remedy: null,
        unknown: false,
      },
    });
    expect(phase(view)).toBe("refused");
    expect(openTurn(view)?.id).toBe(TURN);
    expect(activityOf(view)).toBe("working");
  });

  // ITS WORDS WAIT IN THE QUEUE, so the thread draws no refusal for them, and
  // the answer still running keeps its Stop.
  test("a send withdrawn for an answer still running leaves the thread, the answer open", () => {
    const view = after(
      ...SENT,
      { ...SENT[0]!, key: "k2", text: "And the week before?" } as TurnEvent,
      { type: "withdrawn", key: "k2" },
    );
    expect(view.turns.map((t) => t.key)).toEqual(["k1"]);
    expect(openTurn(view)?.id).toBe(TURN);
    expect(activityOf(view)).toBe("working");
  });

  // NOTHING OF A DELETED CONVERSATION IS IN FLIGHT: the engine stopped its
  // turns as it cleared it and no frame of theirs comes, so an answer still
  // running is drawn stopped, for the deletion, a question on its way is told
  // it was not sent, and it is at work no more. Mutations: mark the
  // conversation deleted alone, or keep a question on its way, and this fails.
  test("a deleted conversation has nothing in flight: its answer stops, and a question on its way was not sent", () => {
    const view = after(
      { type: "created", id: CONV, title: "" },
      ...SENT,
      { ...SENT[0]!, key: "k2", text: "And the week before?" } as TurnEvent,
      { type: "deleted", id: CONV },
    );
    expect(view.deleted).toBe(true);
    expect(view.turns.map((t) => [t.phase, t.stoppedBy ?? null, t.refusal?.code ?? null])).toEqual([
      ["stopped", "conversation_deleted", null],
      ["refused", null, "conversation_deleted"],
    ]);
    expect(activityOf(view)).toBe("idle");
  });

  test("thinking, step running: working", () => {
    expect(phase(after(...SENT, frame("step", 1, { ...STEP, state: "running" })))).toBe("working");
  });

  test("working, step done: still working, the step ticked", () => {
    const view = after(
      ...SENT,
      frame("step", 1, { ...STEP, state: "running" }),
      frame("step", 2, { ...STEP, state: "done", duration_ms: 400 }),
    );
    expect(phase(view)).toBe("working");
    expect(view.turns[0]!.steps).toHaveLength(1);
    expect(view.turns[0]!.steps[0]!.state).toBe("done");
  });

  test("thinking, a delta: working, the answer streaming", () => {
    const view = after(...SENT, frame("delta", 1, { message_id: "m1", text: "Agent SWE" }));
    expect(phase(view)).toBe("working");
    expect(view.turns[0]!.replies).toEqual([{ id: "m1", text: "Agent SWE" }]);
  });

  test("a delta with restart replaces what it drew rather than appending", () => {
    const view = after(
      ...SENT,
      frame("delta", 1, { message_id: "m1", text: "Agent SWE" }),
      frame("delta", 2, { message_id: "m1", text: "Agent CTO", restart: true }),
    );
    expect(view.turns[0]!.replies[0]!.text).toBe("Agent CTO");
  });

  test("thinking or working, a proposal card: awaiting approval", () => {
    const view = after(...SENT, frame("card", 1, proposal("proposed")));
    expect(phase(view)).toBe("awaiting_approval");
    expect(activityOf(view)).toBe("waiting");
  });

  test("a page action the screen declared needs no approval: applying", () => {
    const view = after(
      ...SENT,
      frame("action", 1, { action_id: "a1", name: "work.filters.apply", confirm: "none" }),
    );
    expect(phase(view)).toBe("applying");
  });

  test("the reserved invalidate action moves no phase", () => {
    const view = after(
      ...SENT,
      frame("action", 1, {
        action_id: "a2",
        name: "context.invalidate",
        invalidate: { domain: "tracker", position: "42" },
      }),
    );
    expect(phase(view)).toBe("thinking");
    expect(view.turns[0]!.actions).toHaveLength(1);
  });

  test("awaiting approval, Approve: applying", () => {
    const view = after(...SENT, frame("card", 1, proposal("proposed")), {
      type: "approve",
      proposalId: PROPOSAL_ID,
    });
    expect(phase(view)).toBe("applying");
  });

  test("awaiting approval, the page moved: still waiting, the page card marked stale", () => {
    const view = after(...SENT, frame("card", 1, proposal("proposed", "page")), {
      type: "page_moved",
      revision: "worklet-tasks@00000002",
      revisions: {},
    });
    expect(phase(view)).toBe("awaiting_approval");
    expect(view.turns[0]!.proposals[PROPOSAL_ID]?.pageMoved).toBe(true);
  });

  test("a server proposal is not stale because the page moved", () => {
    const view = after(...SENT, frame("card", 1, proposal("proposed", "server")), {
      type: "page_moved",
      revision: "worklet-tasks@00000002",
      revisions: {},
    });
    expect(view.turns[0]!.proposals[PROPOSAL_ID]).toBeUndefined();
  });

  test("applying, the change settled: working, the card at its state", () => {
    const view = after(
      ...SENT,
      frame("card", 1, proposal("proposed")),
      { type: "approve", proposalId: PROPOSAL_ID },
      { type: "approval_settled", proposalId: PROPOSAL_ID, state: "applied" },
    );
    expect(phase(view)).toBe("working");
    const card = view.turns[0]!.cards[0]!;
    expect(card.card.proposal?.state).toBe("applied");
  });

  test("applying, refused or stale: working again, the failure kept on the card", () => {
    const view = after(
      ...SENT,
      frame("card", 1, proposal("proposed")),
      { type: "approve", proposalId: PROPOSAL_ID },
      {
        type: "approval_failed",
        proposalId: PROPOSAL_ID,
        refusal: { sentence: "Not permitted.", hint: "Ask an admin." },
        unknown: false,
      },
    );
    expect(phase(view)).toBe("awaiting_approval");
    expect(view.turns[0]!.proposals[PROPOSAL_ID]?.refusal).toEqual({
      sentence: "Not permitted.",
      hint: "Ask an admin.",
    });
    // THE NEXT PRESS CLEARS IT: the refusal was about the decision before.
    const again = reduce(view, { type: "approve", proposalId: PROPOSAL_ID });
    expect(again.turns[0]!.proposals[PROPOSAL_ID]?.refusal).toBeNull();
  });

  test("applying, the page applied it: working, the card applied with the page's receipt", () => {
    const view = after(
      ...SENT,
      frame("card", 1, proposal("proposed", "page")),
      { type: "approve", proposalId: PROPOSAL_ID },
      frame("action", 2, { action_id: "a3", name: "work.filter.apply", proposal_id: PROPOSAL_ID }),
      {
        type: "action_local",
        actionId: "a3",
        local: { state: "applied", words: "Applied to Worklet › Tasks.", undoable: false },
      },
    );
    expect(phase(view)).toBe("working");
    const settled = view.turns[0]!.cards[0]!.card.proposal;
    expect(settled?.state).toBe("applied");
    expect(settled?.receipt?.summary).toEqual([{ text: "Applied to Worklet › Tasks." }]);
  });

  test("applying, the page refused it: working, the card failed in the screen's own words", () => {
    const view = after(
      ...SENT,
      frame("card", 1, proposal("proposed", "page")),
      { type: "approve", proposalId: PROPOSAL_ID },
      frame("action", 2, { action_id: "a3", name: "work.filter.apply", proposal_id: PROPOSAL_ID }),
      {
        type: "action_local",
        actionId: "a3",
        local: { state: "blocked", words: "That filter is what the page is.", undoable: false },
      },
    );
    expect(phase(view)).toBe("working");
    expect(view.turns[0]!.cards[0]!.card.proposal?.state).toBe("failed");
    expect(view.turns[0]!.proposals[PROPOSAL_ID]?.failure).toBe("That filter is what the page is.");
  });

  test("applying, another tab took it: the card is left for the engine to move", () => {
    const view = after(
      ...SENT,
      frame("card", 1, proposal("proposed", "page")),
      { type: "approve", proposalId: PROPOSAL_ID },
      frame("action", 2, { action_id: "a3", name: "work.filter.apply", proposal_id: PROPOSAL_ID }),
      {
        type: "action_local",
        actionId: "a3",
        local: { state: "elsewhere", words: "Applied in another tab of Crewlet.", undoable: false },
      },
    );
    expect(phase(view)).toBe("applying");
    expect(view.turns[0]!.cards[0]!.card.proposal?.state).toBe("proposed");
  });

  test("a view change with no card, applied: working, its receipt kept for the thread", () => {
    const view = after(
      ...SENT,
      frame("action", 1, { action_id: "a1", name: "spend.window.apply", confirm: "none" }),
      {
        type: "action_local",
        actionId: "a1",
        local: { state: "applied", words: "Applied to Spend.", undoable: true },
      },
    );
    expect(phase(view)).toBe("working");
    expect(view.turns[0]!.actionStates.a1).toMatchObject({ state: "applied", undoable: true });
  });

  test("applying, unknown: unconfirmed, and the turn stays open for a retry under the same key", () => {
    const view = after(
      ...SENT,
      frame("card", 1, proposal("proposed")),
      { type: "approve", proposalId: PROPOSAL_ID },
      {
        type: "approval_failed",
        proposalId: PROPOSAL_ID,
        refusal: { sentence: "Could not confirm.", hint: null },
        unknown: true,
      },
    );
    expect(phase(view)).toBe("unconfirmed");
    expect(openTurn(view)).not.toBeNull();
  });

  test("any open, done: the done's own state", () => {
    for (const [state, want] of [
      ["completed", "completed"],
      ["stopped", "stopped"],
      ["failed", "failed"],
      ["interrupted", "interrupted"],
      ["expired", "expired"],
      ["budget_exhausted", "budget_exhausted"],
      ["superseded", "completed"],
      ["waiting_for_approval", "awaiting_approval"],
    ] as const) {
      const view = after(...SENT, frame("done", 1, { state, duration_ms: 5000, steps: 2 }));
      expect(phase(view), state).toBe(want);
    }
  });

  test("any open, Stop: stopping until the engine answers, then stopped", () => {
    const stopping = after(...SENT, { type: "stopping", turnId: TURN, cause: "you" });
    expect(stopping.turns[0]!.stopping).toBe(true);
    expect(phase(stopping)).toBe("thinking");
    const stopped = reduce(stopping, { type: "stopped", turnId: TURN, state: "stopped" });
    expect(phase(stopped)).toBe("stopped");
    expect(stopped.turns[0]!.stopping).toBe(false);
  });

  test("a stop that failed is not a stopped turn", () => {
    const view = after(
      ...SENT,
      { type: "stopping", turnId: TURN, cause: "you" },
      { type: "stop_failed", turnId: TURN },
    );
    expect(view.turns[0]!.stopping).toBe(false);
    expect(phase(view)).toBe("thinking");
  });

  test("an error frame fails an open turn and keeps the engine's sentence", () => {
    const view = after(
      ...SENT,
      frame("error", 1, {
        code: "model_unavailable",
        message: "No model answered.",
        retryable: true,
      }),
    );
    expect(phase(view)).toBe("failed");
    expect(view.turns[0]!.error?.message).toBe("No model answered.");
  });

  test("an ended turn is not moved by a late status", () => {
    const view = after(
      ...SENT,
      frame("done", 1, { state: "completed", duration_ms: 1, steps: 0 }),
      frame("status", 2, { state: "working", steps_done: 1 }),
    );
    expect(phase(view)).toBe("completed");
  });

  test("the page a question carried is the one the engine says it used, and none when unused", () => {
    const used = after(
      ...SENT,
      frame("page_context", 1, {
        used: true,
        trimmed: false,
        page: { title: "Worklet › Tasks", screen: "worklet-tasks" },
      }),
    );
    expect(used.turns[0]!.page?.title).toBe("Worklet › Tasks");
    const unused = after(...SENT, frame("page_context", 1, { used: false, trimmed: false }));
    expect(unused.turns[0]!.page).toBeNull();
  });
});

describe("a resumed stream never draws a frame twice", () => {
  test("a frame at or below the seq a turn has is dropped", () => {
    const delta = frame("delta", 1, { message_id: "m1", text: "once" });
    const view = after(...SENT, delta, delta, frame("delta", 1, { message_id: "m1", text: "x" }));
    expect(view.turns[0]!.replies[0]!.text).toBe("once");
    expect(view.turns[0]!.seq).toBe(1);
  });

  test("the seq a turn was accepted after is where it starts", () => {
    const view = after(
      SENT[0]!,
      { type: "accepted", key: "k1", turnId: TURN, afterSeq: 4 },
      frame("delta", 3, { message_id: "m1", text: "old" }),
    );
    expect(view.turns[0]!.replies).toEqual([]);
  });

  test("a snapshot replaces the turn's steps, replies and cards whole", () => {
    const view = after(
      ...SENT,
      frame("delta", 1, { message_id: "m1", text: "partial" }),
      frame("snapshot", 5, {
        messages: [
          {
            id: "q",
            turn_id: TURN,
            role: "user",
            text: "Who?",
            created_at: "2026-10-24T09:41:00Z",
          },
          {
            id: "m1",
            turn_id: TURN,
            role: "assistant",
            text: "Whole answer.",
            created_at: "2026-10-24T09:41:01Z",
          },
        ],
        steps: [{ ...STEP, state: "done" }],
        cards: [],
      }),
    );
    expect(view.turns[0]!.replies).toEqual([{ id: "m1", text: "Whole answer." }]);
    expect(view.turns[0]!.steps).toHaveLength(1);
    expect(view.turns[0]!.cut).toBeUndefined();
  });

  test("a cut snapshot marks the turn, and a later whole one clears the mark", () => {
    const snapshot = (seq: number, cut: boolean) =>
      frame("snapshot", seq, {
        messages: [
          {
            id: "q",
            turn_id: TURN,
            role: "user",
            text: "Who?",
            created_at: "2026-10-24T09:41:00Z",
          },
        ],
        steps: [],
        cards: [],
        ...(cut ? { cut: true } : {}),
      });
    const marked = after(...SENT, snapshot(5, true));
    expect(marked.turns[0]!.cut).toBe(true);
    const cleared = reduce(marked, snapshot(6, false));
    expect(cleared.turns[0]!.cut).toBeUndefined();
  });

  test("a frame for a turn the drawer does not hold changes nothing", () => {
    const view = after(...SENT);
    const stray = reduce(view, {
      type: "frame",
      frame: {
        ...(frame("delta", 9, { message_id: "m", text: "x" }) as { frame: AssistantNarrowFrame })
          .frame,
        turn_id: "other",
      },
    });
    expect(stray).toBe(view);
  });
});

describe("the engine's golden stream, reduced", () => {
  const golden = readFileSync(
    join(repoRoot(), "internal/assistant/wire/testdata/frames.sse"),
    "utf8",
  );
  const frames: AssistantNarrowFrame[] = [];
  createAssistantStreamParser({ frame: (f) => frames.push(f), fault: () => {} }).push(golden);
  const turns = [...new Set(frames.map((f) => f.turn_id))];

  test("a whole turn ends in the done frame's state with its steps, replies and cards", () => {
    const first = turns[0]!;
    let view = after(
      {
        type: "send",
        key: "g1",
        text: "Fix the flaky sign-in test",
        page: null,
        attachments: [],
        mode: "ask",
        at: "2026-10-24T09:41:00Z",
      },
      { type: "accepted", key: "g1", turnId: first, afterSeq: 0 },
    );
    for (const f of frames.filter((x) => x.turn_id === first))
      view = reduce(view, { type: "frame", frame: f });
    const turn = view.turns[0]!;
    const done = frames.find((f) => f.turn_id === first && f.kind === "done");
    expect(done?.kind).toBe("done");
    expect(turn.phase).toBe(
      done?.kind === "done"
        ? done.done.state === "waiting_for_approval"
          ? "awaiting_approval"
          : done.done.state
        : "",
    );
    expect(turn.steps.length).toBeGreaterThan(0);
    expect(turn.replies.length).toBeGreaterThan(0);
    expect(turn.cards.length).toBe(
      frames.filter((f) => f.turn_id === first && f.kind === "card").length,
    );
    expect(view.title).not.toBe("");
  });

  test("replayed twice, a turn reads exactly as once", () => {
    const first = turns[0]!;
    const start = after(
      {
        type: "send",
        key: "g1",
        text: "q",
        page: null,
        attachments: [],
        mode: "ask",
        at: "2026-10-24T09:41:00Z",
      },
      { type: "accepted", key: "g1", turnId: first, afterSeq: 0 },
    );
    const own = frames.filter((x) => x.turn_id === first);
    const once = own.reduce((v, f) => reduce(v, { type: "frame", frame: f }), start);
    const twice = [...own, ...own].reduce((v, f) => reduce(v, { type: "frame", frame: f }), start);
    expect(twice).toEqual(once);
  });

  test("a resume that could not be filled draws the snapshot, then the error, then ends", () => {
    const second = turns[1]!;
    let view = after(
      {
        type: "send",
        key: "g2",
        text: "q",
        page: null,
        attachments: [],
        mode: "ask",
        at: "2026-10-24T09:42:00Z",
      },
      { type: "accepted", key: "g2", turnId: second, afterSeq: 0 },
    );
    for (const f of frames.filter((x) => x.turn_id === second))
      view = reduce(view, { type: "frame", frame: f });
    const turn = view.turns[0]!;
    expect(turn.error).not.toBeNull();
    expect(openTurn(view)).toBeNull();
  });
});

describe("a reloaded transcript's compliance reads", () => {
  test("are kept on the conversation for its owner to see, and a new conversation has none (D06)", () => {
    const reads = [{ reader: "admin.ada", reason: "Legal hold 42", at: "2026-10-24T10:00:00Z" }];
    const view = after({
      type: "transcript",
      transcript: {
        conversation: {
          id: CONV,
          title: "Spend",
          title_set_by: "model",
          last_turn_state: null,
          open_turn_id: null,
          last_turn_browsing: false,
          last_turn_needs_input: false,
          created_at: "2026-10-24T09:00:00Z",
          updated_at: "2026-10-24T09:05:00Z",
          last_activity_at: "2026-10-24T09:05:00Z",
        },
        messages: [],
        steps: [],
        cards: [],
        open_turn: null,
        audit_reads: reads,
        turns: [],
      },
    });
    expect(view.auditReads).toEqual(reads);
    expect(reduce(view, { type: "reset" }).auditReads).toEqual([]);
  });
});

describe("a conversation read again", () => {
  /** A turn of a transcript: its id, asked in SENT's words, or what the engine recorded of it. */
  type Held =
    | string
    | {
        turn: string;
        text: string;
        attachments?: AssistantFileRef[];
        browser?: AssistantTurnBrowser;
        asked?: AssistantTurnAsked;
      };
  /** The engine's transcript of conversation `id`, one question for each of `turns`, none open. */
  const read = (id: string, ...turns: Held[]): TurnEvent => {
    const held = turns.map((t) =>
      typeof t === "string" ? { turn: t, text: "Who spent most?" } : t,
    );
    return {
      type: "transcript",
      transcript: {
        conversation: {
          id,
          title: "Spend",
          title_set_by: "model",
          last_turn_state: null,
          open_turn_id: null,
          last_turn_browsing: false,
          last_turn_needs_input: false,
          created_at: "2026-10-24T09:00:00Z",
          updated_at: "2026-10-24T09:05:00Z",
          last_activity_at: "2026-10-24T09:05:00Z",
        },
        messages: held.map(({ turn, text, attachments }, i) => ({
          id: `m${i}`,
          turn_id: turn,
          role: "user" as const,
          text,
          created_at: "2026-10-24T09:00:00Z",
          ...(attachments ? { attachments } : {}),
        })),
        steps: [],
        cards: [],
        open_turn: null,
        audit_reads: [],
        turns: held.map(({ turn, browser, asked }) => ({
          turn_id: turn,
          state: "completed" as const,
          ...(browser ? { browser } : {}),
          ...(asked ? { asked } : {}),
        })),
      },
    };
  };
  const busy = {
    code: "assistant_busy",
    sentence: "Question limit reached.",
    hint: null,
    retryAfterSeconds: 30,
    remedy: null,
    unknown: false,
  };

  // THIS TAB'S QUESTIONS THE ENGINE HAS NOT TAKEN are in no read: those ending
  // the conversation, on their way or turned away by the engine, stay at its
  // end after what the read holds, a refusal's words with them; one the
  // engine took is the read's to hold, one the thread went on past goes, as a
  // reload drops it, and a transcript of another conversation keeps none.
  // Mutation: draw the read's turns alone, or keep every question never
  // taken, and this fails.
  test("keeps this tab's questions the engine never took at its end, and a transcript of another keeps none", () => {
    const OTHER = "99999999-9999-4999-8999-999999999999";
    const TAKEN = "88888888-8888-4888-8888-888888888888";
    const shown = after(read(CONV, TURN), {
      ...SENT[0]!,
      key: "k2",
    } as TurnEvent);
    const refused = reduce(reduce(shown, { type: "refused", key: "k2", refusal: busy }), {
      ...SENT[0]!,
      key: "k3",
    } as TurnEvent);
    const again = reduce(refused, read(CONV, TURN));
    expect(again.turns.map((t) => [t.key, t.phase])).toEqual([
      [TURN, "completed"],
      ["k2", "refused"],
      ["k3", "sending"],
    ]);
    expect(again.turns[1]!.refusal).toEqual(busy);
    const taken = reduce(again, { type: "accepted", key: "k3", turnId: TAKEN, afterSeq: 0 });
    expect(reduce(taken, read(CONV, TURN)).turns.map((t) => t.key)).toEqual([TURN]);
    expect(reduce(refused, read(OTHER, TURN)).turns.map((t) => t.key)).toEqual([TURN]);
  });

  // A QUESTION WHOSE OUTCOME IS UNKNOWN may have landed: its answer was lost,
  // or the engine said it cannot tell. A read holding a turn that holds it
  // draws the thread as the engine holds it, without it or any question
  // before it, which the thread may have gone on past: kept after what the
  // read holds, a question the engine took was drawn twice, once as not sent.
  // A read holding none shows the engine did not take it, and keeps it with
  // every question before it; the first question of a conversation may be any
  // turn. One asked after it is kept. Mutations: keep every question with no
  // turn, only drop the unknown one, tell an unknown outcome by the code
  // alone, drop it whatever the read holds, or count a question as a turn.
  test.each([
    {
      outcome: "an answer lost",
      code: "",
      sentence: "The question could not be sent. Check your connection and try again.",
      retryAfterSeconds: null,
    },
    {
      outcome: "the engine unable to tell",
      code: "unavailable",
      sentence: "Can't answer right now. Try again in a moment, or ask another node.",
      retryAfterSeconds: 2,
    },
  ])("leaves a question to a read holding a turn that holds it, for $outcome", (said) => {
    const TAKEN = "88888888-8888-4888-8888-888888888888";
    const unknown: SendRefusal = {
      code: said.code,
      sentence: said.sentence,
      hint: null,
      retryAfterSeconds: said.retryAfterSeconds,
      remedy: null,
      unknown: true,
    };
    const asked = (view: ConversationView, key: string, refusal?: SendRefusal) => {
      const sending = reduce(view, { ...SENT[0]!, key } as TurnEvent);
      return refusal ? reduce(sending, { type: "refused", key, refusal }) : sending;
    };
    const drawn = (view: ConversationView) => view.turns.map((t) => [t.key, t.phase]);
    const shown = after(read(CONV, TURN));
    const unanswered = asked(shown, "k2", unknown);
    expect(drawn(reduce(unanswered, read(CONV, TURN, TAKEN)))).toEqual([
      [TURN, "completed"],
      [TAKEN, "completed"],
    ]);
    expect(drawn(reduce(unanswered, read(CONV, TURN)))).toEqual([
      [TURN, "completed"],
      ["k2", "refused"],
    ]);
    const gonePast = asked(asked(shown, "k1", busy), "k2", unknown);
    expect(drawn(reduce(gonePast, read(CONV, TURN, TAKEN)))).toEqual([
      [TURN, "completed"],
      [TAKEN, "completed"],
    ]);
    expect(drawn(reduce(gonePast, read(CONV, TURN)))).toEqual([
      [TURN, "completed"],
      ["k1", "refused"],
      ["k2", "refused"],
    ]);
    const later = asked(asked(unanswered, "k3", busy), "k4");
    expect(drawn(reduce(later, read(CONV, TURN, TAKEN)))).toEqual([
      [TURN, "completed"],
      [TAKEN, "completed"],
      ["k3", "refused"],
      ["k4", "sending"],
    ]);
    const first = asked(after({ type: "created", id: CONV, title: "" }), "k5", unknown);
    expect(drawn(reduce(first, read(CONV)))).toEqual([["k5", "refused"]]);
    expect(drawn(reduce(first, read(CONV, TAKEN)))).toEqual([[TAKEN, "completed"]]);
  });

  // A QUESTION IS PLACED BY WHAT WAS DRAWN AS IT WAS ASKED: a read drawn while
  // it was on its way may hold its own turn, drawn before it, so the turn
  // drawn before it is no measure of what began since. Mutation: place it by
  // that turn, or as it is refused, and a question whose answer was lost
  // after a read drew its turn stays drawn twice, once as not sent.
  test("places a question by the turns drawn as it was asked, not by a read drawn on its way", () => {
    const TAKEN = "88888888-8888-4888-8888-888888888888";
    const sending = after(read(CONV, TURN), { ...SENT[0]!, key: "k2" } as TurnEvent);
    const lost = reduce(reduce(sending, read(CONV, TURN, TAKEN)), {
      type: "refused",
      key: "k2",
      refusal: { ...busy, code: "", retryAfterSeconds: null, unknown: true },
    });
    expect(lost.turns.map((t) => [t.id, t.phase])).toEqual([
      [TURN, "completed"],
      [TAKEN, "completed"],
      ["", "refused"],
    ]);
    expect(reduce(lost, read(CONV, TURN, TAKEN)).turns.map((t) => [t.id, t.phase])).toEqual([
      [TURN, "completed"],
      [TAKEN, "completed"],
    ]);
  });

  // A TURN AFTER THOSE DRAWN AS A QUESTION WAS ASKED IS NOT IT FOR THAT: one
  // asked on another device, or in another tab whose read was still out, may
  // have begun before it. Only a turn holding the question as the engine
  // records it is: the person's words, trimmed as the engine trims, a
  // credential in them replaced by its marker, and their images, each once; a
  // run in the desktop browser by the step it works; the plan's own question
  // by its step and act. Dropped for any other, a question the engine never
  // took lost its words. Mutations: drop it for any turn after those drawn,
  // tell it by its words alone, trim as the browser does, read the marker as
  // words or as nothing, or count an image twice.
  const image = (file_id: string): AssistantFileRef => ({
    file_id,
    name: `${file_id}.png`,
    media_type: "image/png",
    size: 1,
    download: `/assistant/files/${file_id}`,
  });
  const PREPARE = ASSISTANT_PLAN_ASK_QUESTIONS.prepare;
  const RUN = "Do this plan step in my browser.";
  const KEY = "Sign in with sk-ant-api03-EXAMPLE-NOT-A-REAL-KEY, then ship it";
  /** What a question is sent with, or what a turn holds of it, past its words "Ship it?". */
  interface Recorded {
    text?: string;
    attachments?: AssistantFileRef[];
    browser?: AssistantTurnBrowser;
    asked?: AssistantTurnAsked;
  }
  test.each<{ held: string; sent: Recorded; turn: Recorded; taken: boolean }>([
    {
      held: "a turn asked elsewhere in other words",
      sent: {},
      turn: { text: "Asked on the phone" },
      taken: false,
    },
    { held: "its words, trimmed", sent: { text: "  Ship it?\n" }, turn: {}, taken: true },
    {
      held: "its words, trimmed as the engine trims: NEL is space, BOM is not",
      sent: { text: "\ufeffShip it?\u0085" },
      turn: { text: "\ufeffShip it?" },
      taken: true,
    },
    {
      held: "its words, a credential in them redacted",
      sent: { text: KEY },
      turn: { text: "Sign in with [REDACTED:api-key], then ship it" },
      taken: true,
    },
    {
      held: "other words around a credential redacted",
      sent: { text: KEY },
      turn: { text: "Sign in with [REDACTED:api-key], then hold it" },
      taken: false,
    },
    {
      held: "a credential redacted where its words have none",
      sent: { text: "Sign in with , then ship it" },
      turn: { text: "Sign in with [REDACTED:api-key], then ship it" },
      taken: false,
    },
    {
      held: "its words and images, each once",
      sent: { attachments: [image("f1"), image("f1")] },
      turn: { attachments: [image("f1")] },
      taken: true,
    },
    {
      held: "its words with other images",
      sent: { attachments: [image("f1")] },
      turn: { attachments: [image("f2")] },
      taken: false,
    },
    {
      held: "a run in the desktop browser of its step",
      sent: { text: "", browser: { plan_id: "p1", step: "s1" } },
      turn: { text: RUN, browser: { plan_id: "p1", step: "s1" } },
      taken: true,
    },
    {
      held: "a run in the desktop browser of another step",
      sent: { text: "", browser: { plan_id: "p1", step: "s1" } },
      turn: { text: RUN, browser: { plan_id: "p1", step: "s2" } },
      taken: false,
    },
    {
      held: "the plan's own question about its step",
      sent: { text: PREPARE, asked: { plan_id: "p1", step: "s1", act: "prepare" } },
      turn: { text: PREPARE, asked: { plan_id: "p1", step: "s1", act: "prepare" } },
      taken: true,
    },
    {
      held: "the plan's own question about another step, in the same words",
      sent: { text: PREPARE, asked: { plan_id: "p1", step: "s1", act: "prepare" } },
      turn: { text: PREPARE, asked: { plan_id: "p1", step: "s2", act: "prepare" } },
      taken: false,
    },
    {
      held: "the plan's own question, for the person's question in its words",
      sent: { text: PREPARE },
      turn: { text: PREPARE, asked: { plan_id: "p1", step: "s1", act: "prepare" } },
      taken: false,
    },
  ])("tells a question's own turn by what the engine records of it: $held", (c) => {
    const ELSEWHERE = "77777777-7777-4777-8777-777777777777";
    const sent = reduce(after(read(CONV, TURN)), {
      ...SENT[0]!,
      key: "k2",
      text: "Ship it?",
      ...c.sent,
    } as TurnEvent);
    const lost = reduce(sent, {
      type: "refused",
      key: "k2",
      refusal: { ...busy, code: "", retryAfterSeconds: null, unknown: true },
    });
    const again = reduce(lost, read(CONV, TURN, { turn: ELSEWHERE, text: "Ship it?", ...c.turn }));
    expect(again.turns.map((t) => [t.key, t.phase])).toEqual([
      [TURN, "completed"],
      [ELSEWHERE, "completed"],
      ...(c.taken ? [] : [["k2", "refused"]]),
    ]);
  });

  // EACH TURN IS ONE QUESTION'S, claimed in the order they were asked: of two
  // whose outcome is unknown, asked after the same turns, a read holding the
  // first alone keeps the second, in other words or the same ones. Dropped
  // with the first, a question the engine never took lost its words.
  // Mutations: let a turn stand for two, or drop every question before the
  // newest a turn after those drawn may be, and this fails.
  test.each([
    { words: "other words", second: "Second?", reads: ["First?"], kept: ["k3"] },
    { words: "the same words", second: "First?", reads: ["First?"], kept: ["k3"] },
    { words: "other words, both taken", second: "Second?", reads: ["First?", "Second?"], kept: [] },
  ])(
    "keeps a second question whose outcome is unknown that a read holds no turn for, in $words",
    (c) => {
      const unknown = { ...busy, code: "", retryAfterSeconds: null, unknown: true };
      const ask = (view: ConversationView, key: string, text: string) =>
        reduce(reduce(view, { ...SENT[0]!, key, text } as TurnEvent), {
          type: "refused",
          key,
          refusal: unknown,
        });
      const lost = ask(ask(after(read(CONV, TURN)), "k2", "First?"), "k3", c.second);
      const turns = c.reads.map((text, i) => ({
        turn: `8888888${i}-8888-4888-8888-888888888888`,
        text,
      }));
      const again = reduce(lost, read(CONV, TURN, ...turns));
      expect(again.turns.map((t) => t.key)).toEqual([TURN, ...turns.map((t) => t.turn), ...c.kept]);
    },
  );

  // A READ THE ENGINE ANSWERED AFTER TAKING THIS TAB'S QUESTION, before the
  // answer to the question came, holds its turn: that is the question, and
  // the one on its way leaves as the answer names it. Mutation: name the one
  // on its way whatever the read holds, and the question is drawn twice.
  test("draws once a question whose turn a read drew before the engine's answer to it came", () => {
    const TAKEN = "88888888-8888-4888-8888-888888888888";
    const sending = after(read(CONV, TURN), { ...SENT[0]!, key: "k2" } as TurnEvent);
    const drawn = reduce(sending, read(CONV, TURN, TAKEN));
    expect(drawn.turns.map((t) => [t.id, t.phase])).toEqual([
      [TURN, "completed"],
      [TAKEN, "completed"],
      ["", "sending"],
    ]);
    const taken = reduce(drawn, { type: "accepted", key: "k2", turnId: TAKEN, afterSeq: 0 });
    expect(taken.turns.map((t) => [t.id, t.phase])).toEqual([
      [TURN, "completed"],
      [TAKEN, "completed"],
    ]);
  });
});

describe("a reloaded transcript", () => {
  test("is grouped by turn, the page each question carried kept, and the open turn left open", () => {
    const view = after({
      type: "transcript",
      transcript: {
        conversation: {
          id: CONV,
          title: "Spend",
          title_set_by: "model",
          last_turn_state: null,
          open_turn_id: null,
          last_turn_browsing: false,
          last_turn_needs_input: false,
          created_at: "2026-10-24T09:00:00Z",
          updated_at: "2026-10-24T09:05:00Z",
          last_activity_at: "2026-10-24T09:05:00Z",
        },
        messages: [
          {
            id: "q1",
            turn_id: "t1",
            role: "user",
            text: "One?",
            created_at: "2026-10-24T09:00:00Z",
            page: { title: "Worklet › Tasks", screen: "worklet-tasks" },
          },
          {
            id: "a1",
            turn_id: "t1",
            role: "assistant",
            text: "One.",
            created_at: "2026-10-24T09:00:01Z",
          },
          {
            id: "q2",
            turn_id: "t2",
            role: "user",
            text: "Two?",
            created_at: "2026-10-24T09:05:00Z",
          },
        ],
        steps: [],
        cards: [],
        open_turn: {
          turn_id: "t2",
          state: "running",
          stream_url: "/assistant/conversations/x/stream?turn=t2",
          after_seq: 7,
        },
        audit_reads: [],
        turns: [],
      },
    });
    expect(view.turns.map((t) => [t.question, t.phase, t.page?.title ?? null])).toEqual([
      ["One?", "completed", "Worklet › Tasks"],
      ["Two?", "working", null],
    ]);
    expect(view.turns[1]!.seq).toBe(7);
    // ANSWERED WHEN ITS LAST REPLY WAS WRITTEN, and not yet for a turn with none.
    expect(view.turns.map((t) => t.answeredAt)).toEqual(["2026-10-24T09:00:01Z", null]);
  });
});

// A TURN'S FOOT SAYS WHEN IT ANSWERED, not when it was asked: a turn that
// waited minutes on an approval read "7m ago" the moment it finished.
// Mutation: leave answeredAt to the question's time, or ignore the done frame.
describe("when a turn answered", () => {
  test("is its done frame's time", () => {
    const view = after(...SENT, {
      type: "frame",
      frame: {
        v: 1,
        conversation_id: CONV,
        turn_id: TURN,
        seq: 9,
        at: "2026-10-24T09:48:00Z",
        kind: "done",
        done: { state: "completed", duration_ms: 420_000, steps: 3 },
      } as unknown as AssistantNarrowFrame,
    });
    const turn = view.turns[0]!;
    expect(turn.answeredAt).toBe("2026-10-24T09:48:00Z");
    expect(turn.answeredAt).not.toBe(turn.askedAt);
  });
});

describe("a reloaded transcript's ended turns", () => {
  test("a turn stopped or failed before it wrote a word keeps its outcome", () => {
    const view = after({
      type: "transcript",
      transcript: {
        conversation: {
          id: CONV,
          title: "awdwad",
          title_set_by: "model",
          last_turn_state: null,
          open_turn_id: null,
          last_turn_browsing: false,
          last_turn_needs_input: false,
          created_at: "2026-10-24T09:00:00Z",
          updated_at: "2026-10-24T09:05:00Z",
          last_activity_at: "2026-10-24T09:05:00Z",
        },
        messages: [
          {
            id: "q1",
            turn_id: "t1",
            role: "user",
            text: "awdwad",
            created_at: "2026-10-24T09:00:00Z",
          },
          {
            id: "q2",
            turn_id: "t2",
            role: "user",
            text: "Add a role",
            created_at: "2026-10-24T09:01:00Z",
          },
          {
            id: "q3",
            turn_id: "t3",
            role: "user",
            text: "Agents?",
            created_at: "2026-10-24T09:02:00Z",
          },
        ],
        steps: [],
        cards: [],
        open_turn: null,
        audit_reads: [],
        turns: [
          { turn_id: "t1", state: "stopped" },
          {
            turn_id: "t2",
            state: "failed",
            error: {
              code: "model_timeout",
              message: "Ask Crewlet's model took too long to answer.",
              retryable: false,
            },
          },
          { turn_id: "t3", state: "completed", browser: { plan_id: "p1", step: "make-key" } },
        ],
      },
    });
    expect(view.turns.map((t) => [t.question, t.phase, t.error?.code ?? null])).toEqual([
      ["awdwad", "stopped", null],
      ["Add a role", "failed", "model_timeout"],
      ["Agents?", "completed", null],
    ]);
    // THE ENGINE'S RECORD OF A BROWSER RUN'S STEP, which the live send carried too.
    expect(view.turns.map((t) => t.browser ?? null)).toEqual([
      null,
      null,
      { plan_id: "p1", step: "make-key" },
    ]);
  });
});

describe("a reloaded transcript's plan questions", () => {
  // THE PLAN'S OWN QUESTION IS DRAWN AS THE PLAN'S after a reload (ADR-0186):
  // the engine names the step it asked about on the turn, and nothing but
  // that record makes a question the plan's. Mutation: read the plan's
  // question as the person's on a reload, and this fails.
  test("are the plan's, as the engine recorded them, and every other question is the person's", () => {
    const question = (id: string, turn: string, text: string) => ({
      id,
      turn_id: turn,
      role: "user" as const,
      text,
      created_at: "2026-10-24T09:00:00Z",
    });
    const view = after({
      type: "transcript",
      transcript: {
        conversation: {
          id: CONV,
          title: "Invite the reader",
          title_set_by: "model",
          last_turn_state: null,
          open_turn_id: null,
          last_turn_browsing: false,
          last_turn_needs_input: false,
          created_at: "2026-10-24T09:00:00Z",
          updated_at: "2026-10-24T09:05:00Z",
          last_activity_at: "2026-10-24T09:05:00Z",
        },
        messages: [
          question("q1", "t1", ASSISTANT_PLAN_ASK_QUESTIONS.missing),
          question("q2", "t2", "please do it for me"),
        ],
        steps: [],
        cards: [],
        open_turn: null,
        audit_reads: [],
        turns: [
          {
            turn_id: "t1",
            state: "completed",
            asked: { plan_id: "p1", step: "invite", act: "missing" },
          },
          { turn_id: "t2", state: "completed" },
        ],
      },
    });
    expect(view.turns.map((t) => t.asked ?? null)).toEqual([
      { plan_id: "p1", step: "invite", act: "missing" },
      null,
    ]);
  });
});

describe("a reloaded transcript's steps", () => {
  const step = (id: string, turn: string | undefined, index: number) => ({
    step_id: id,
    ...(turn === undefined ? {} : { turn_id: turn }),
    index,
    tool: "list_agents",
    label: "Read the agents",
    state: "done" as const,
    started_at: "2026-10-24T09:00:00Z",
  });

  test("are drawn under the turn each names, and one naming none under no turn", () => {
    const view = after({
      type: "transcript",
      transcript: {
        conversation: {
          id: CONV,
          title: null,
          title_set_by: null,
          last_turn_state: null,
          open_turn_id: null,
          last_turn_browsing: false,
          last_turn_needs_input: false,
          created_at: "2026-10-24T09:00:00Z",
          updated_at: "2026-10-24T09:05:00Z",
          last_activity_at: "2026-10-24T09:05:00Z",
        },
        messages: [
          {
            id: "q1",
            turn_id: "t1",
            role: "user",
            text: "One?",
            created_at: "2026-10-24T09:00:00Z",
          },
          {
            id: "q2",
            turn_id: "t2",
            role: "user",
            text: "Two?",
            created_at: "2026-10-24T09:05:00Z",
          },
        ],
        steps: [
          step("s1", "t1", 1),
          step("s2", "t2", 1),
          step("s3", "t2", 2),
          step("s4", undefined, 1),
        ],
        cards: [],
        open_turn: null,
        audit_reads: [],
        turns: [],
      },
    });
    expect(view.turns.map((t) => t.steps.map((s) => s.step_id))).toEqual([["s1"], ["s2", "s3"]]);
  });
});

describe("a browser run reads as one state until it ends", () => {
  /** The turn sent from a plan step's browser button, and accepted. */
  const BOUND: TurnEvent[] = [
    {
      ...(SENT[0] as Extract<TurnEvent, { type: "send" }>),
      browser: { plan_id: "p1", step: "make-key" },
    },
    SENT[1]!,
  ];
  /** One browser call: run, park on it, and resume on the tab's report. */
  const call = (at: number): TurnEvent[] => [
    frame("step", at, {
      ...STEP,
      tool: "browser_act",
      label: "Pressing a control",
      state: "running",
    }),
    frame("step", at + 1, {
      ...STEP,
      tool: "browser_act",
      label: "Pressing a control",
      state: "waiting",
    }),
    frame("status", at + 2, { state: "waiting_for_approval", steps_done: 1 }),
    frame("done", at + 3, { state: "waiting_for_approval", steps: 1, duration_ms: 900 }),
    frame("status", at + 4, { state: "thinking", steps_done: 1 }),
    frame("step", at + 5, {
      ...STEP,
      tool: "browser_act",
      label: "Pressing a control",
      state: "done",
    }),
  ];

  // EVERY PARK AND RESUME OF A BROWSER CALL IS THE SAME RUN: its phase, and
  // so the Stop button, the Ask button and the conversation's row, never
  // read a wait for the person's approval. Mutation: map a bound turn's park
  // to awaiting_approval, as an unbound one is, and this fails.
  test("parks on its browser calls and resumes without ever leaving browsing", () => {
    let view = after(...BOUND);
    expect(phase(view)).toBe("browsing");
    const seen = new Set<string>();
    for (const event of [...call(1), ...call(7), ...call(13)]) {
      view = reduce(view, event);
      seen.add(`${phase(view)}/${activityOf(view)}`);
    }
    expect([...seen]).toEqual(["browsing/working"]);
    expect(openTurn(view)).not.toBeNull();
  });

  // A CHANGE OF ITS OWN WAITS ON THE PERSON: the one approval a run asks for
  // reads as one, and the run is browsing again once it is applied.
  test("waits for the person only on a change of its own, then runs on", () => {
    const view = after(...BOUND, ...call(1), frame("card", 7, proposal("proposed")));
    expect(phase(view)).toBe("awaiting_approval");
    expect(activityOf(view)).toBe("waiting");
    const applying = reduce(view, { type: "approve", proposalId: PROPOSAL_ID });
    expect(phase(applying)).toBe("applying");
    const settled = reduce(applying, {
      type: "approval_settled",
      proposalId: PROPOSAL_ID,
      state: "applied",
    });
    expect(phase(settled)).toBe("browsing");
  });

  test("ends where the engine ends it, and a new question ends a parked one", () => {
    const ended = after(
      ...BOUND,
      ...call(1),
      frame("done", 7, { state: "completed", steps: 1, duration_ms: 2000 }),
    );
    expect(phase(ended)).toBe("completed");
    const parked = after(...BOUND, ...call(1).slice(0, 4));
    expect(phase(parked)).toBe("browsing");
    const next = reduce(
      reduce(parked, { ...(SENT[0] as Extract<TurnEvent, { type: "send" }>), key: "k2" }),
      {
        type: "accepted",
        key: "k2",
        turnId: "77777777-7777-4777-8777-777777777777",
        afterSeq: 0,
      },
    );
    expect(next.turns[0]!.phase).toBe("completed");
  });

  // AN UNBOUND TURN'S PARK IS STILL A WAIT ON THE PERSON.
  test("a turn bound to no browser step still waits for approval when it parks", () => {
    const view = after(
      ...SENT,
      frame("done", 1, { state: "waiting_for_approval", steps: 0, duration_ms: 1 }),
    );
    expect(phase(view)).toBe("awaiting_approval");
  });
});
