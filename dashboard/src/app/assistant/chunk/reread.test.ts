/**
 * A conversation read as it opens, as another tab moves it or as this tab's
 * question may have landed: a read the engine refused naming a wait, or one
 * for a question it named a wait on, is made once the wait is out, quietly,
 * and no sooner; leaving it or its deletion drops either, and a newer read
 * the first alone. Nothing of this tab's own question drops a read, which
 * keeps that question and its stream until an answer is drawn, an earlier
 * turn's receipt after it, and one that may have landed that none of its
 * turns holds. One found gone is followed no more. A refusal naming none is
 * said in the engine's words until a read answers. One moved while its
 * opening's read was out is read again once drawn. A decision answered after
 * its conversation was left or deleted, or refused after it was left,
 * follows nothing.
 */

import { cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { afterMicrotasks, eventually } from "~/test/settle.ts";
import type { AssistantProposalCard } from "~/contract/assistant.ts";
import { bindTurn, holdScope, scopeEnded } from "~/lib/desktop/scopes.ts";

const { call, openTurnStream, closed, reads, posts, decisions } = vi.hoisted(() => {
  /** A read of the conversation the session asked, held until a case answers it. */
  interface Held {
    answer: (transcript: unknown) => void;
    refuse: (err: unknown) => void;
  }
  const reads: { held: Held[]; asked: (() => void)[] } = { held: [], asked: [] };
  /** What each question the session sends is answered, in turn: a turn id or an error thrown, now or to come. */
  const posts: { answers: (string | Error | Promise<string | Error>)[] } = { answers: [] };
  /** Every close of a stream the session opened. */
  const closed = vi.fn();
  /** What each decision the session sends is answered, in turn. */
  const decisions: { answers: Promise<unknown>[] } = { answers: [] };
  return {
    reads,
    posts,
    decisions,
    closed,
    call: vi.fn(async (route: string, ..._rest: unknown[]) => {
      if (route === "GET /assistant/conversations/{id}") {
        return new Promise((answer, refuse) => {
          reads.held.push({ answer, refuse });
          for (const asked of reads.asked.splice(0)) asked();
        });
      }
      if (route === "POST /assistant/conversations/{id}/turns") {
        const next = await (posts.answers.shift() ?? "turn");
        if (next instanceof Error) throw next;
        return { turn_id: next, stream_url: `/assistant/stream?turn=${next}`, after_seq: 0 };
      }
      if (route.startsWith("POST /assistant/proposals/{id}/")) {
        const next = decisions.answers.shift();
        if (next === undefined) throw new Error("no answer for the decision");
        return next;
      }
      throw new Error(`no answer for ${route}`);
    }),
    openTurnStream: vi.fn((_url: string) => ({ close: closed })),
  };
});

vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
  openTurnStream,
}));

const {
  approve,
  ask,
  conversation,
  decline,
  newConversation,
  openConversation,
  resetSessionForTest,
  send,
  useConversation,
  useMovedElsewhere,
} = await import("./session.ts");
const { RestError } = await import("~/protocol/rest.ts");
const { NOT_SENT } = await import("./turn.ts");

const CONVERSATION = "6f1c2b3a-4d5e-4f60-8a7b-9c0d1e2f3a4b";
const FIRST = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d";
const MOVED = "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e";
const LATER = "3d4e5f6a-7b8c-4d9e-8f0a-1b2c3d4e5f6a";
/** The turn the person's own question starts. */
const QUESTION = "2c3d4e5f-6a7b-4c8d-8e9f-0a1b2c3d4e5f";
/** The words this tab asks its own question in, as the engine records them on its turn. */
const ASKED = "Ship it?";
/** Another conversation of the person's. */
const OTHER = "4e5f6a7b-8c9d-4e0f-9a1b-2c3d4e5f6a7b";
/** The turn a decision on a card resumes. */
const RESUMED = "5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c";
const GET = "GET /assistant/conversations/{id}";

/**
 * The conversation as the engine answers it: one question per turn, none
 * open, `QUESTION`'s asked in `ASKED`.
 */
function transcript(...turns: string[]) {
  return {
    conversation: { id: CONVERSATION, title: "Release" },
    messages: turns.map((turn, i) => ({
      id: `m${i}`,
      turn_id: turn,
      role: "user",
      text: turn === QUESTION ? ASKED : `Question ${i}`,
      created_at: "2026-12-07T09:00:00Z",
    })),
    steps: [],
    cards: [],
    open_turn: null,
    audit_reads: [],
    turns: turns.map((turn) => ({ turn_id: turn, state: "completed" })),
  };
}

/** The conversation as the engine answers it while `open`, its last turn, runs. */
function running(open: string, ...turns: string[]) {
  const read = transcript(...turns, open);
  return {
    ...read,
    open_turn: {
      turn_id: open,
      state: "running",
      stream_url: `/assistant/stream?turn=${open}`,
      after_seq: 0,
    },
    turns: read.turns.map((t) => (t.turn_id === open ? { ...t, state: "running" } : t)),
  };
}

/** The engine's `503` for a read it cannot answer now: naming a wait of `seconds`, or none. */
function unavailable(seconds: number | null, detail = "") {
  return new RestError(
    503,
    { error: "unavailable", message: "Crewlet can't answer this right now.", detail },
    seconds,
    true,
  );
}

/** The `n`th read of the conversation the session asked, once it has. */
async function read(n: number) {
  while (reads.held.length < n) await new Promise<void>((asked) => reads.asked.push(asked));
  return reads.held[n - 1]!;
}

/** How many times the session read the conversation. */
const readCount = () => call.mock.calls.filter(([route]) => route === GET).length;

/** Another tab of this browser telling that the conversation moved to `turn`. */
function anotherTabMoved(turn: string = MOVED): void {
  const tab = new BroadcastChannel("crewlet-assistant-conversations");
  tab.postMessage({ kind: "moved", conversation: CONVERSATION, turn });
  tab.close();
}

/** Another tab of this browser telling that it renamed the conversation, a move naming no turn. */
function anotherTabRenamed(): void {
  const tab = new BroadcastChannel("crewlet-assistant-conversations");
  tab.postMessage({ kind: "moved", conversation: CONVERSATION });
  tab.close();
}

/** Another tab of this browser telling that the conversation was deleted. */
function anotherTabDeleted(): void {
  const tab = new BroadcastChannel("crewlet-assistant-conversations");
  tab.postMessage({ kind: "deleted", conversation: CONVERSATION });
  tab.close();
}

/** The conversation open, as the panel draws it (the store's listener opens the tabs' channel). */
async function shown() {
  const panel = renderHook(() => useConversation());
  const n = reads.held.length + 1;
  const opened = openConversation(CONVERSATION);
  (await read(n)).answer(transcript(FIRST));
  await opened;
  return panel;
}

/** Answer read `n`, refused as `err`, and let the session weigh it. */
async function refuse(n: number, err: unknown): Promise<void> {
  (await read(n)).refuse(err);
  await afterMicrotasks();
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
});

afterEach(() => {
  cleanup();
  resetSessionForTest();
  vi.useRealTimers();
  call.mockClear();
  openTurnStream.mockClear();
  closed.mockClear();
  reads.held.length = 0;
  reads.asked.length = 0;
  posts.answers.length = 0;
  decisions.answers.length = 0;
  sessionStorage.clear();
});

// THE ENGINE NAMED A WAIT: the conversation is read again once it is out, and
// no sooner, quietly, the conversation kept as drawn meanwhile; its answer
// draws the move. Mutation: drop the refusal as before (nothing reads it
// again until the next move), or read again at once, and this fails.
test("a conversation read again that the engine refused naming a wait is read again once the wait is out", async () => {
  await shown();
  anotherTabMoved();
  await refuse(2, unavailable(2));
  await vi.advanceTimersByTimeAsync(1_999);
  expect(readCount()).toBe(2);
  await vi.advanceTimersByTimeAsync(1);
  expect(readCount()).toBe(3);
  // QUIETLY: the conversation drawn as it was, and nothing said, until then.
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST]);
  expect(conversation().behind).toBeNull();
  (await read(3)).answer(transcript(FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED]);
});

// A NEWER MOVE READS AT ONCE, as the loader's newer read does, and the read
// an earlier refusal had due goes with it, whether the newer one answers
// (even before the move reached the node it read) or is refused naming a
// wait of its own, which is then the only one. Mutation: keep the read due
// across a newer read, and a read comes at the old wait.
test("a newer read drops the read an earlier refusal had due, whether it answers or names a wait of its own", async () => {
  await shown();
  // ANSWERED, before the wait is out.
  anotherTabMoved();
  await refuse(2, unavailable(2));
  anotherTabMoved();
  (await read(3)).answer(transcript(FIRST));
  await afterMicrotasks();
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(3);
  // REFUSED, naming a longer wait: read once, at its own.
  anotherTabMoved();
  await refuse(4, unavailable(2));
  anotherTabMoved();
  await refuse(5, unavailable(5));
  await vi.advanceTimersByTimeAsync(4_999);
  expect(readCount()).toBe(5);
  await vi.advanceTimersByTimeAsync(1);
  expect(readCount()).toBe(6);
  (await read(6)).answer(transcript(FIRST, MOVED));
  await afterMicrotasks();
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(6);
});

// THIS TAB'S OWN QUESTION CARRIES ONLY ITS OWN TURN: taken inside the
// engine's wait, it drops nothing, and the conversation is read once the wait
// is out, the question's stream going meanwhile; the answer draws both.
// Mutation: let the question's stream drop the read due, and the move is
// never drawn.
test("this tab's own question taken inside the engine's wait leaves the move to the read made once the wait is out", async () => {
  await shown();
  anotherTabMoved();
  await refuse(2, unavailable(2));
  posts.answers.push(QUESTION);
  await send(ASKED, null);
  expect(openTurnStream).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(1_999);
  expect(readCount()).toBe(2);
  await vi.advanceTimersByTimeAsync(1);
  expect(readCount()).toBe(3);
  expect(closed).not.toHaveBeenCalled();
  (await read(3)).answer(running(QUESTION, FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED, QUESTION]);
  expect(openTurnStream).toHaveBeenCalledTimes(2);
});

// A QUESTION ON ITS WAY AS THE WAIT RUNS OUT is no reason to skip the read:
// the answer draws the move, the question kept at its end, where it lands
// taken (followed) or turned away (its refusal said, and the box's wait with
// it). Mutations: leave the read to the question, and the move is never
// drawn; drop the question from what a read draws, and it is lost.
test.each([
  ["taken", QUESTION],
  [
    "turned away",
    new RestError(429, { error: "assistant_busy", message: "Question limit reached." }, 30, true),
  ],
] as const)(
  "a read made as the engine's wait runs out under this tab's question on its way draws the move, the question kept at its end and %s",
  async (_, landed) => {
    await shown();
    anotherTabMoved();
    await refuse(2, unavailable(2));
    let land!: (answer: string | Error) => void;
    posts.answers.push(new Promise<string | Error>((resolve) => (land = resolve)));
    const sent = send(ASKED, null);
    await vi.advanceTimersByTimeAsync(2_000);
    expect(readCount()).toBe(3);
    (await read(3)).answer(transcript(FIRST, MOVED));
    await afterMicrotasks();
    const drawn = () => conversation().turns.map((t) => [t.id, t.phase]);
    expect(drawn()).toEqual([
      [FIRST, "completed"],
      [MOVED, "completed"],
      ["", "sending"],
    ]);
    land(landed);
    await sent;
    expect(drawn()).toEqual([
      [FIRST, "completed"],
      [MOVED, "completed"],
      typeof landed === "string" ? [QUESTION, "thinking"] : ["", "refused"],
    ]);
    await vi.advanceTimersByTimeAsync(30_000);
    expect(readCount()).toBe(3);
  },
);

// A READ MADE UNDER THIS TAB'S OWN STREAM leaves it going until an answer is
// drawn, which follows the turn from there: refused, it closed the question's
// stream for good, its turn drawn working with nothing reading it. Mutation:
// close the streams as the read is sent, and this fails.
test("a read made again after the engine's wait leaves this tab's question followed until an answer is drawn", async () => {
  await shown();
  anotherTabMoved();
  await read(2);
  posts.answers.push(QUESTION);
  await send(ASKED, null);
  await refuse(2, unavailable(2));
  await vi.advanceTimersByTimeAsync(2_000);
  expect(readCount()).toBe(3);
  const full = "This node's state log is full.";
  await refuse(3, unavailable(null, full));
  expect(closed).not.toHaveBeenCalled();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, QUESTION]);
  expect(conversation().behind).toBe(full);
  anotherTabMoved();
  (await read(4)).answer(running(QUESTION, FIRST, MOVED));
  await afterMicrotasks();
  expect(closed).toHaveBeenCalledTimes(1);
  expect(openTurnStream).toHaveBeenCalledTimes(2);
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED, QUESTION]);
  expect(conversation().behind).toBeNull();
});

// AN ANSWER OLDER THAN THIS TAB'S OWN QUESTION, sent before the engine took
// it and holding no word of it, is not drawn: drawn, it dropped the
// question, whose answer then went unseen. The conversation is read again
// at once. Mutation: draw every answer of the newest read, and this fails.
test("an answer read before this tab's question was taken that lacks it is not drawn: the conversation is read again", async () => {
  await shown();
  anotherTabMoved();
  await read(2);
  posts.answers.push(QUESTION);
  await send(ASKED, null);
  (await read(2)).answer(transcript(FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, QUESTION]);
  expect(closed).not.toHaveBeenCalled();
  expect(readCount()).toBe(3);
  (await read(3)).answer(running(QUESTION, FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED, QUESTION]);
  expect(openTurnStream).toHaveBeenCalledTimes(2);
});

// AN ANSWER THE ENGINE GAVE AFTER TAKING THIS TAB'S QUESTION, before the
// answer to the question came, holds its turn: drawn, it follows the turn,
// and the question's answer then neither draws it twice nor follows it
// again. Mutation: follow the question's turn as its answer comes, whatever
// is drawn, and its stream is opened twice.
test("a question whose turn a read drew before the engine's answer to it came is drawn once and followed once", async () => {
  await shown();
  anotherTabMoved();
  await read(2);
  let land!: (answer: string | Error) => void;
  posts.answers.push(new Promise<string | Error>((resolve) => (land = resolve)));
  const sent = send(ASKED, null);
  (await read(2)).answer(running(QUESTION, FIRST, MOVED));
  await afterMicrotasks();
  expect(openTurnStream).toHaveBeenCalledTimes(1);
  land(QUESTION);
  await sent;
  expect(conversation().turns.map((t) => [t.id, t.phase])).toEqual([
    [FIRST, "completed"],
    [MOVED, "completed"],
    [QUESTION, "working"],
  ]);
  expect(openTurnStream).toHaveBeenCalledTimes(1);
  expect(closed).not.toHaveBeenCalled();
});

/** The answer to a question that never came back: a dropped connection. */
const lost = () => new RestError(0, {}, null, false);

// A QUESTION WHOSE OUTCOME IS UNKNOWN may have landed: its answer was lost,
// or this tab failed where nothing places the failure before the question
// left. Nobody named a wait, so the conversation is read for it at once, and
// a read holding a turn in its words draws it once, as the engine holds it,
// and follows it. Mutations: read nothing at the loss, or read either as the
// engine's refusal, and this fails.
test.each([
  { outcome: "an answer lost", answer: lost },
  { outcome: "a fault of this tab's own", answer: () => new TypeError("the tab failed") },
])(
  "a question asked into $outcome is read for at once, and drawn once where the engine took it",
  async ({ answer }) => {
    await shown();
    posts.answers.push(answer());
    await send(ASKED, null);
    expect(readCount()).toBe(2);
    (await read(2)).answer(running(QUESTION, FIRST));
    await afterMicrotasks();
    expect(conversation().turns.map((t) => [t.id, t.phase])).toEqual([
      [FIRST, "completed"],
      [QUESTION, "working"],
    ]);
    expect(openTurnStream.mock.calls.map(([url]) => url)).toEqual([
      `/assistant/stream?turn=${QUESTION}`,
    ]);
  },
);

/** The engine's `503` for a question it cannot account for (`outcome: unknown`), naming a wait of 2 s. */
const unaccounted = () =>
  new RestError(
    503,
    {
      error: "unavailable",
      message: "Can't answer right now. Try again in a moment, or ask another node.",
      outcome: "unknown",
      op_id: "op-1",
    },
    2,
    true,
  );

// THE ENGINE UNABLE TO TELL names the wait after which asking again settles
// it: the conversation is read for the question once that is out, and no
// sooner, as a read made at once may come before the question lands; that
// read draws it once where the engine took it. Mutations: read at once, read
// it as the engine's refusal, or tell an unknown outcome by its code alone,
// and this fails.
test("a question the engine could not account for is read for once the wait it named is out, and drawn once where the engine took it", async () => {
  await shown();
  posts.answers.push(unaccounted());
  await send(ASKED, null);
  await vi.advanceTimersByTimeAsync(1_999);
  expect(readCount()).toBe(1);
  await vi.advanceTimersByTimeAsync(1);
  expect(readCount()).toBe(2);
  (await read(2)).answer(running(QUESTION, FIRST));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => [t.id, t.phase])).toEqual([
    [FIRST, "completed"],
    [QUESTION, "working"],
  ]);
});

// THAT WAIT IS THE QUESTION'S OWN, apart from the conversation's read due: a
// read made inside it (another tab's rename, read at once or after a wait of
// its own) may answer before the question lands, so it settles nothing in
// place of the read made once the wait is out, which draws the question once
// where the engine took it. Mutation: wait on the read due, which a newer
// read drops, and the question stays drawn as not sent while it is answered.
test.each([
  {
    order: "a rename read at once, without it",
    meanwhile: async () => {
      (await read(2)).answer(transcript(FIRST));
      return 500;
    },
    between: [
      [FIRST, "completed"],
      ["", "refused"],
    ],
  },
  {
    order: "a rename read after a wait of its own, without it",
    meanwhile: async () => {
      await refuse(2, unavailable(1));
      await vi.advanceTimersByTimeAsync(1_000);
      (await read(3)).answer(transcript(FIRST));
      return 1_500;
    },
    between: [
      [FIRST, "completed"],
      ["", "refused"],
    ],
  },
  {
    order: "a rename read at once, holding it",
    meanwhile: async () => {
      (await read(2)).answer(running(QUESTION, FIRST));
      return 500;
    },
    between: [
      [FIRST, "completed"],
      [QUESTION, "working"],
    ],
  },
])(
  "a read made inside a question's wait settles nothing in its place, with $order: it is read for once the wait is out",
  async ({ meanwhile, between }) => {
    await shown();
    posts.answers.push(unaccounted());
    await send(ASKED, null);
    await vi.advanceTimersByTimeAsync(500);
    anotherTabRenamed();
    const at = await meanwhile();
    await afterMicrotasks();
    const drawn = () => conversation().turns.map((t) => [t.id, t.phase]);
    expect(drawn()).toEqual(between);
    const before = readCount();
    await vi.advanceTimersByTimeAsync(1_999 - at);
    expect(readCount()).toBe(before);
    await vi.advanceTimersByTimeAsync(1);
    expect(readCount()).toBe(before + 1);
    (await read(before + 1)).answer(running(QUESTION, FIRST));
    await afterMicrotasks();
    expect(drawn()).toEqual([
      [FIRST, "completed"],
      [QUESTION, "working"],
    ]);
  },
);

// AND IT GOES WITH ITS CONVERSATION: leaving it or its deletion before the
// wait is out reads nothing. Mutation: keep a question's wait past either,
// and the conversation is read again all the same.
test.each([
  { order: "the conversation left", meanwhile: async () => newConversation() },
  { order: "the conversation deleted", meanwhile: async () => anotherTabDeleted() },
])(
  "a question's wait goes with its conversation: with $order before it is out, nothing is read when it is",
  async ({ meanwhile }) => {
    await shown();
    posts.answers.push(unaccounted());
    await send(ASKED, null);
    await meanwhile();
    await afterMicrotasks();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(readCount()).toBe(1);
  },
);

// ONE THE ENGINE DID NOT TAKE stays, said as not sent, for the box to take its
// words back (`bounce.ts`), whatever this tab had not drawn as it asked: a
// turn asked on another device, one another tab told of whose read was still
// out, or its own earlier question that landed while its answer was lost.
// The read made at once holds none in its words. Dropped, it went before any
// panel was open to take them, and they were lost. Mutations: leave every
// question whose outcome is unknown to the read, or drop it for any turn
// after those drawn as it was asked, and this fails.
test.each<{ undrawn: string; lose: () => Promise<string[]> }>([
  {
    undrawn: "nothing",
    lose: async () => {
      posts.answers.push(lost());
      await send("Hold it?", null);
      (await read(2)).answer(transcript(FIRST));
      return [];
    },
  },
  {
    undrawn: "a turn asked on another device",
    lose: async () => {
      posts.answers.push(lost());
      await send("Hold it?", null);
      (await read(2)).answer(transcript(FIRST, LATER));
      return [LATER];
    },
  },
  {
    undrawn: "a turn another tab told of, its read still out",
    lose: async () => {
      anotherTabMoved();
      await read(2);
      let land!: (answer: string | Error) => void;
      posts.answers.push(new Promise<string | Error>((resolve) => (land = resolve)));
      const sent = send("Hold it?", null);
      (await read(2)).answer(transcript(FIRST, MOVED));
      await afterMicrotasks();
      land(lost());
      await sent;
      (await read(3)).answer(transcript(FIRST, MOVED));
      return [MOVED];
    },
  },
  {
    undrawn: "this tab's own earlier question, taken",
    lose: async () => {
      posts.answers.push(lost(), lost());
      await send(ASKED, null);
      await send("Hold it?", null);
      (await read(3)).answer(transcript(FIRST, QUESTION));
      return [QUESTION];
    },
  },
])(
  "a question whose answer was lost that the engine did not take stays, said as not sent, beside $undrawn",
  async ({ lose }) => {
    await shown();
    const drawn = await lose();
    await afterMicrotasks();
    expect(conversation().turns.map((t) => [t.id, t.phase, t.question])).toEqual([
      [FIRST, "completed", "Question 0"],
      ...drawn.map((turn, i) => [
        turn,
        "completed",
        turn === QUESTION ? ASKED : `Question ${i + 1}`,
      ]),
      ["", "refused", "Hold it?"],
    ]);
    expect(conversation().turns.at(-1)?.refusal?.sentence).toBe(
      "The question could not be sent. Check your connection and try again.",
    );
  },
);

// A READ DRAWN WHILE THIS TAB'S QUESTION WAS ON ITS WAY may hold its turn, and
// nothing here can tell, as a transcript names no question's request: one
// whose answer was then lost is read for at once, with no other tab moving,
// and that read draws the engine's thread alone. Mutations: read nothing at
// the loss, and it stays drawn twice, once as not sent, until some other read
// comes; place it by the turn drawn before it, and that read keeps it.
test("a question whose answer was lost after a read drew its turn is drawn once by the read made at once", async () => {
  await shown();
  anotherTabMoved();
  await read(2);
  let land!: (answer: string | Error) => void;
  posts.answers.push(new Promise<string | Error>((resolve) => (land = resolve)));
  const sent = send(ASKED, null);
  (await read(2)).answer(running(QUESTION, FIRST, MOVED));
  await afterMicrotasks();
  land(lost());
  await sent;
  expect(readCount()).toBe(3);
  (await read(3)).answer(running(QUESTION, FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => [t.id, t.phase])).toEqual([
    [FIRST, "completed"],
    [MOVED, "completed"],
    [QUESTION, "working"],
  ]);
});

// ASKED AGAIN BEFORE THAT READ ANSWERS, into its own running answer, the
// engine answers that an answer is still running, and the newer read that
// follows draws the question once. Mutation: keep a question whose outcome is
// unknown at the end of what a read draws whatever it holds, and it is drawn
// twice, the second time saying it could not be sent.
test("a question whose answer was lost, asked again into its own answer, is drawn once by the read that follows", async () => {
  await shown();
  posts.answers.push(lost());
  ask({ text: ASKED, page: null, attachments: [], browserPage: null });
  await afterMicrotasks();
  expect(readCount()).toBe(2);
  posts.answers.push(
    new RestError(
      409,
      { error: "assistant_turn_running", message: "An answer is still running." },
      null,
      true,
    ),
  );
  ask({ text: ASKED, page: null, attachments: [], browserPage: null });
  (await read(3)).answer(running(QUESTION, FIRST));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => [t.id, t.phase])).toEqual([
    [FIRST, "completed"],
    [QUESTION, "working"],
  ]);
});

// A DECISION'S RECEIPT ON AN EARLIER TURN, read beside the conversation's
// stream, goes on through a read drawn after it: the answer follows the
// running turn in place of the conversation's stream alone, and one sent
// before the decision holds no word of its receipt. Mutation: close every
// stream as an answer is drawn, and the receipt is never read.
test("a decision's receipt on an earlier turn is read on through a conversation read again", async () => {
  renderHook(() => useConversation());
  const opened = openConversation(CONVERSATION);
  (await read(1)).answer(running(QUESTION, FIRST));
  await opened;
  anotherTabMoved();
  await read(2);
  decisions.answers.push(
    Promise.resolve({
      proposal: { id: "p1", state: "approved" },
      turn_id: FIRST,
      stream_url: `/assistant/stream?turn=${FIRST}`,
      after_seq: 0,
    }),
  );
  await approve({ proposal_id: "p1", digest: `sha256:${"a".repeat(64)}` } as AssistantProposalCard);
  expect(openTurnStream.mock.calls.map(([url]) => url)).toEqual([
    `/assistant/stream?turn=${QUESTION}`,
    `/assistant/stream?turn=${FIRST}`,
  ]);
  const [own] = openTurnStream.mock.results.map((r) => r.value as unknown);
  (await read(2)).answer(running(QUESTION, FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED, QUESTION]);
  expect(openTurnStream).toHaveBeenCalledTimes(3);
  expect(closed.mock.contexts).toHaveLength(1);
  expect(closed.mock.contexts[0]).toBe(own);
});

// NO WAIT REPAIRS IT: the engine's own words are said under the conversation,
// which stays as drawn, and nothing asks again on a timer; a later refusal
// naming a wait is waited out quietly, the words standing, and the next read
// that answers takes them away, as its deletion does. One that gave no words
// is still said. Mutations: say nothing (the conversation silently stays
// behind), take the words away at a refusal naming a wait, or read again on
// a timer, and this fails.
test("a conversation read again that the engine refused naming no wait says its words until a read answers, and asks nothing on a timer", async () => {
  await shown();
  const full = "This node's state log is full. An administrator frees room before it takes more.";
  anotherTabMoved();
  await refuse(2, unavailable(null, full));
  expect(conversation().behind).toBe(full);
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST]);
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(2);
  anotherTabMoved();
  await refuse(3, unavailable(2));
  expect(conversation().behind).toBe(full);
  await vi.advanceTimersByTimeAsync(2_000);
  expect(conversation().behind).toBe(full);
  (await read(4)).answer(transcript(FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().behind).toBeNull();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED]);
  anotherTabMoved(LATER);
  await refuse(5, new RestError(503, { error: "unavailable" }, null, true));
  expect(conversation().behind).toBe(NOT_SENT);
  anotherTabDeleted();
  await eventually(() => expect(conversation().deleted).toBe(true));
  expect(conversation().behind).toBeNull();
});

// A DELETED CONVERSATION IS READ NO MORE, whether another tab told of its
// deletion or this tab's question found it gone during the engine's wait.
// Mutations: keep the read due past either deletion, and it is read again.
test("a conversation deleted during the engine's wait is not read again, whoever found it gone", async () => {
  await shown();
  anotherTabMoved();
  await refuse(2, unavailable(2));
  anotherTabDeleted();
  await eventually(() => expect(conversation().deleted).toBe(true));
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(2);

  await shown();
  anotherTabMoved();
  await refuse(4, unavailable(2));
  posts.answers.push(
    new RestError(404, { error: "not_found", message: "No such record." }, null, true),
  );
  await send("And the release notes?", null);
  expect(conversation().deleted).toBe(true);
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(4);
});

// A CONVERSATION FOUND GONE IS FOLLOWED NO MORE, whoever found it: its
// stream and an earlier turn's receipt close, its turns' scopes in the app
// end and its answer is drawn stopped for the deletion, as no frame of theirs
// comes to end them (the engine stops the turns of a conversation it clears).
// Mutation: leave one a read or a question of this tab's found gone followed,
// and this fails.
test.each([
  [
    "a read made again",
    async () => {
      anotherTabMoved();
      await refuse(
        2,
        new RestError(404, { error: "not_found", message: "No such record." }, null, true),
      );
    },
  ],
  [
    "this tab's question",
    async () => {
      posts.answers.push(
        new RestError(404, { error: "not_found", message: "No such record." }, null, true),
      );
      await send("And the release notes?", null);
    },
  ],
  [
    "another tab",
    async () => {
      anotherTabDeleted();
      await eventually(() => expect(conversation().deleted).toBe(true));
    },
  ],
])("a conversation found gone by %s follows none of its turns", async (_, findGone) => {
  holdScope({ scopeId: "scope-1", kind: "github", upload: null });
  bindTurn("scope-1", CONVERSATION, QUESTION);
  renderHook(() => useConversation());
  const opened = openConversation(CONVERSATION);
  (await read(1)).answer(running(QUESTION, FIRST));
  await opened;
  decisions.answers.push(
    Promise.resolve({
      proposal: { id: "p1", state: "approved" },
      turn_id: FIRST,
      stream_url: `/assistant/stream?turn=${FIRST}`,
      after_seq: 0,
    }),
  );
  await approve({ proposal_id: "p1", digest: `sha256:${"a".repeat(64)}` } as AssistantProposalCard);
  expect(openTurnStream).toHaveBeenCalledTimes(2);
  expect(scopeEnded("scope-1")).toBe(false);
  await findGone();
  expect(conversation().deleted).toBe(true);
  expect(closed).toHaveBeenCalledTimes(2);
  expect(scopeEnded("scope-1")).toBe(true);
  expect(conversation().turns.find((t) => t.id === QUESTION)).toMatchObject({
    phase: "stopped",
    stoppedBy: "conversation_deleted",
  });
});

// THE READ DUE IS THE CONVERSATION'S, NOT THE PANEL'S: leaving the
// conversation before the wait is out reads nothing, while the panel closed
// (no listener of the store left), the tab hidden and the panel opened again
// neither drop nor double it, as none stops the conversation's stream.
// Mutations: keep the read due after the conversation is left, or tie it to
// the panel's listener, and this fails.
test("a read due goes with its conversation: leaving it drops the read, and the panel closed, the tab hidden or the panel opened again changes nothing", async () => {
  await shown();
  anotherTabMoved();
  await refuse(2, unavailable(2));
  newConversation();
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(2);

  await shown();
  anotherTabMoved();
  await refuse(4, unavailable(2));
  // EVERY PANEL CLOSED, the first one's listener with it.
  cleanup();
  const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
  try {
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(2_000);
    expect(readCount()).toBe(5);
  } finally {
    visibility.mockRestore();
  }
  await refuse(5, unavailable(2));
  renderHook(() => useConversation());
  await vi.advanceTimersByTimeAsync(2_000);
  expect(readCount()).toBe(6);
  (await read(6)).answer(transcript(FIRST, MOVED));
  await afterMicrotasks();
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(6);
});

// A MESSAGE REFUSED FOR AN ANSWER IT CANNOT SEE waits for the conversation's
// read, and the engine's wait is part of that read: it goes once the read made
// again lands, never at the refusal. Mutation: end the message's wait at a
// refusal naming one, and it is sent into the answer the read was for.
test("a message refused for an answer still running waits through the read made again after the engine's wait", async () => {
  await shown();
  posts.answers.push(
    new RestError(
      409,
      { error: "assistant_turn_running", message: "An answer is still running." },
      null,
      true,
    ),
  );
  const posted = () =>
    call.mock.calls.filter(([route]) => route === "POST /assistant/conversations/{id}/turns")
      .length;
  expect(ask({ text: "Ship it", page: null, attachments: [], browserPage: null })).toBe("sent");
  await refuse(2, unavailable(2));
  expect(posted()).toBe(1);
  await vi.advanceTimersByTimeAsync(2_000);
  expect(posted()).toBe(1);
  (await read(3)).answer(transcript(FIRST, MOVED));
  await afterMicrotasks();
  expect(posted()).toBe(2);
});

// AN OPENING THE ENGINE REFUSED NAMING A WAIT is read again once the wait is
// out, and no sooner, the conversation drawn as opening meanwhile with
// nothing said; the opening settles as the read made again lands. Mutation:
// say the refusal at once, as before, or read again at once, and this fails.
test("a conversation opened that the engine refused naming a wait is read again once the wait is out, drawn as opening meanwhile", async () => {
  let settled = false;
  const opened = openConversation(CONVERSATION).then(() => (settled = true));
  await refuse(1, unavailable(2));
  expect(conversation().opening).toEqual({ id: CONVERSATION, state: "reading", sentence: null });
  await vi.advanceTimersByTimeAsync(1_999);
  expect(readCount()).toBe(1);
  await vi.advanceTimersByTimeAsync(1);
  expect(readCount()).toBe(2);
  expect(conversation().opening?.state).toBe("reading");
  expect(settled).toBe(false);
  (await read(2)).answer(transcript(FIRST));
  await opened;
  expect(conversation().opening).toBeNull();
  expect(conversation().id).toBe(CONVERSATION);
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST]);
});

// NO WAIT REPAIRS IT, and a read made again may find the conversation gone:
// either is said at once, in the engine's words, and the opening rejects, so
// a tab that restored it after a reload starts afresh on one that is gone.
// Nothing asks again on a timer. Mutation: wait out a refusal naming none.
test("a conversation opened that the engine refused naming no wait, or found gone, says so at once and asks nothing on a timer", async () => {
  const full = "This node's state log is full. An administrator frees room before it takes more.";
  const failed = expect(openConversation(CONVERSATION)).rejects.toBeInstanceOf(RestError);
  await refuse(1, unavailable(null, full));
  expect(conversation().opening).toEqual({ id: CONVERSATION, state: "failed", sentence: full });
  await failed;
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(1);

  const gone = expect(openConversation(CONVERSATION)).rejects.toBeInstanceOf(RestError);
  await refuse(2, unavailable(2));
  await vi.advanceTimersByTimeAsync(2_000);
  await refuse(
    3,
    new RestError(404, { error: "not_found", message: "No such record." }, null, true),
  );
  expect(conversation().opening).toEqual({ id: CONVERSATION, state: "missing", sentence: null });
  await gone;
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(3);
});

// AN OPENING WHOSE CONVERSATION ANOTHER TAB DELETED before the engine's wait
// was out reads nothing more, and fails as one a read finds gone does, so a
// tab that restored it after a reload starts afresh. Mutations: keep the read
// due past the deletion, or resolve the opening on it, and this fails.
test("an opening whose conversation another tab deleted during the engine's wait reads nothing more, and fails", async () => {
  renderHook(() => useConversation());
  const failed = expect(openConversation(CONVERSATION)).rejects.toThrow();
  await refuse(1, unavailable(2));
  anotherTabDeleted();
  await failed;
  expect(conversation().opening).toEqual({ id: CONVERSATION, state: "missing", sentence: null });
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(1);
});

// AN OPENING LEFT BEFORE ITS WAIT IS OUT reads nothing more: a new
// conversation started, or the conversation opened again (Try again, or from
// Conversations), drops the read it had due, and the opening it left
// resolves, saying nothing. Mutation: read again at the old wait whatever
// left it, and this fails.
test("an opening left before the engine's wait is out reads nothing more, and resolves", async () => {
  let left = false;
  void openConversation(CONVERSATION).then(() => (left = true));
  await refuse(1, unavailable(2));
  newConversation();
  await afterMicrotasks();
  expect(left).toBe(true);
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(1);

  let replaced = false;
  void openConversation(CONVERSATION).then(() => (replaced = true));
  await refuse(2, unavailable(2));
  const again = openConversation(CONVERSATION);
  await afterMicrotasks();
  expect(replaced).toBe(true);
  expect(readCount()).toBe(3);
  (await read(3)).answer(transcript(FIRST));
  await again;
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(3);
  expect(conversation().id).toBe(CONVERSATION);
});

// A MOVE TOLD WHILE THE CONVERSATION IS BEING OPENED is read once it is
// drawn, where it came after the read it is drawn from was sent; one told
// during the engine's wait is in the read made after it. Mutation: drop a
// move told while the conversation opens, as before, and the turn another
// tab started is not drawn.
test("a conversation another tab moved while its opening's read was out is read again once drawn", async () => {
  renderHook(() => useConversation());
  const moved = renderHook(() => useMovedElsewhere());
  const opened = openConversation(CONVERSATION);
  await read(1);
  anotherTabMoved();
  await eventually(() => expect(moved.result.current).toBe(1));
  (await read(1)).answer(transcript(FIRST));
  await opened;
  expect(readCount()).toBe(2);
  (await read(2)).answer(transcript(FIRST, MOVED));
  await afterMicrotasks();
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED]);

  const again = openConversation(CONVERSATION);
  await refuse(3, unavailable(2));
  anotherTabMoved(LATER);
  await eventually(() => expect(moved.result.current).toBe(2));
  await vi.advanceTimersByTimeAsync(2_000);
  (await read(4)).answer(transcript(FIRST, MOVED, LATER));
  await again;
  await vi.advanceTimersByTimeAsync(30_000);
  expect(readCount()).toBe(4);
  expect(conversation().turns.map((t) => t.id)).toEqual([FIRST, MOVED, LATER]);
});

// A DECISION'S TURN IS ITS OWN CONVERSATION'S: one answered after the person
// left for another is told for its own, and its stream is left for that one
// to read once drawn again, never followed in place of the conversation now
// opening. Mutations: follow the answer's turn whatever is shown, or tell it
// for the conversation shown, and this fails.
test.each([
  ["an approval", "approve"],
  ["a decline", "decline"],
] as const)(
  "%s answered after its conversation was left is told for it, and follows nothing in the one opened meanwhile",
  async (_, decision) => {
    await shown();
    let answer!: (decided: unknown) => void;
    decisions.answers.push(new Promise((resolve) => (answer = resolve)));
    const card = { proposal_id: "p1", digest: `sha256:${"a".repeat(64)}` } as AssistantProposalCard;
    const deciding = (decision === "approve" ? approve : decline)(card);
    const told: unknown[] = [];
    const tab = new BroadcastChannel("crewlet-assistant-conversations");
    tab.onmessage = (event: MessageEvent<unknown>) => told.push(event.data);
    try {
      const opening = openConversation(OTHER);
      await refuse(2, unavailable(2));
      answer({
        proposal: { id: "p1", state: decision === "approve" ? "approved" : "declined" },
        turn_id: RESUMED,
        stream_url: `/assistant/stream?turn=${RESUMED}`,
        after_seq: 0,
      });
      await deciding;
      expect(openTurnStream).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(2_000);
      expect(readCount()).toBe(3);
      (await read(3)).answer({
        ...transcript(FIRST),
        conversation: { id: OTHER, title: "Hiring" },
      });
      await opening;
      expect(conversation().id).toBe(OTHER);
      expect(conversation().opening).toBeNull();
      expect(openTurnStream).not.toHaveBeenCalled();
      await eventually(() =>
        expect(told).toEqual([{ kind: "moved", conversation: CONVERSATION, turn: RESUMED }]),
      );
    } finally {
      tab.close();
    }
  },
);

// A DELETED CONVERSATION HAS NO TURN TO FOLLOW, as a reconnect already holds:
// a decision answered after another tab deleted it opens no stream under the
// notice that says so. Mutation: follow the answer's turn whether or not its
// conversation was deleted, and this fails.
test("a decision answered after another tab deleted its conversation follows nothing", async () => {
  await shown();
  let answer!: (decided: unknown) => void;
  decisions.answers.push(new Promise((resolve) => (answer = resolve)));
  const card = { proposal_id: "p1", digest: `sha256:${"a".repeat(64)}` } as AssistantProposalCard;
  const deciding = approve(card);
  anotherTabDeleted();
  await eventually(() => expect(conversation().deleted).toBe(true));
  answer({
    proposal: { id: "p1", state: "approved" },
    turn_id: RESUMED,
    stream_url: `/assistant/stream?turn=${RESUMED}`,
    after_seq: 0,
  });
  await deciding;
  expect(openTurnStream).not.toHaveBeenCalled();
});

// A REFUSED DECISION'S TURN IS ITS OWN CONVERSATION'S TOO: no stream comes
// with the refusal, and the turn is read again only where that conversation
// is still shown, never as the conversation opened in its place, whose
// stream it would dial again. Mutation: read again whatever turn is shown.
test("a decision the engine refused, answered after its conversation was left, reads nothing again in the one opened meanwhile", async () => {
  await shown();
  let refuseDecision!: (err: unknown) => void;
  decisions.answers.push(new Promise((_, reject) => (refuseDecision = reject)));
  const card = { proposal_id: "p1", digest: `sha256:${"a".repeat(64)}` } as AssistantProposalCard;
  const deciding = approve(card);
  const opened = openConversation(OTHER);
  (await read(2)).answer({
    ...transcript(LATER),
    conversation: { id: OTHER, title: "Hiring" },
    open_turn: {
      turn_id: LATER,
      state: "running",
      stream_url: `/assistant/stream?turn=${LATER}`,
      after_seq: 0,
    },
    turns: [{ turn_id: LATER, state: "running" }],
  });
  await opened;
  expect(conversation().id).toBe(OTHER);
  expect(openTurnStream).toHaveBeenCalledTimes(1);
  refuseDecision(
    new RestError(
      409,
      { error: "proposal_stale", message: "The record this change was prepared against moved." },
      null,
      true,
    ),
  );
  await deciding;
  expect(openTurnStream).toHaveBeenCalledTimes(1);
});
