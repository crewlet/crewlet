/**
 * A message the person sends while an answer is at work is kept, never
 * refused: drawn after the thread as waiting, sent once the answer ends,
 * stopped for, edited or withdrawn by the person, and never an answer to what
 * the turn waits on. The engine's own refusal of a second turn (409
 * `assistant_turn_running`) becomes the waiting message too.
 *
 * Mutation: post the person's message whatever the turn's state (the drawer
 * before the queue), and every case here fails.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import { AppAnnouncer } from "~/app/announcer.tsx";
import { repoRoot } from "~/test/engineFiles.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { FrameReadings } from "~/app/Shell.tsx";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { withDerived } from "~/test/org.ts";
import { ASSISTANT_INPUT_MAX_RUNES } from "~/contract/assistant.ts";
import { noteFront, resetFrontForTest } from "~/lib/desktop/front.ts";
import { resetPageContextForTest, setFramePage } from "../context.ts";
import { Drawer } from "./Drawer.tsx";
import {
  conversation,
  newConversation,
  openConversation,
  resetSessionForTest,
  send,
} from "./session.ts";
import { sendNowLabel } from "./Queued.tsx";
import { EMPTY, openTurn, reduce, type SendRefusal, type TurnEvent } from "./turn.ts";

const CONVERSATION = "403212ed-5a4a-586d-8af6-c62411a17c2f";
/** The golden's turn, which parks on a change for the person to approve. */
const FIRST_TURN = "3db96f52-a891-5953-9735-0ae522cf6347";
const SECOND_TURN = "9a0c6f1e-2b3d-4e5f-8a9b-0c1d2e3f4a5b";
/** A plan's own question about its step "next": its request, and the step as the engine records it. */
const PREPARE_NEXT = {
  request: { card_id: "7f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f", step: "next", act: "prepare" },
  asked: { plan_id: "0193a5c0-0000-7000-8000-00000000a001", step: "next", act: "prepare" },
} as const;
/** A turn another tab started, which this one learns of only by reading the conversation. */
const ELSEWHERE_TURN = "5d1f7c2a-0b4e-4c3d-9a8b-7e6f5d4c3b2a";
const GOLDEN = readFileSync(
  join(repoRoot(), "internal/assistant/wire/testdata/frames.sse"),
  "utf8",
);
const PARKS = GOLDEN.split("\n\n")
  .filter((block) => block.includes(`${FIRST_TURN}.`))
  .map((block) => `${block}\n\n`)
  .join("");

const FOLLOW_UP = "Add a step for the release notes";

beforeEach(() => {
  resetSessionForTest();
  resetPageContextForTest();
  sessionStorage.clear();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

/** An answer of the engine's, under its mark (`~/test/engineAnswer.ts`). */
const json = (body: unknown, status = 200) => engineJson(body, status);

const streamOf = (turn: string) => `/assistant/conversations/${CONVERSATION}/stream?turn=${turn}`;

/** One frame of `turn` as the engine writes it. */
function frame(turn: string, seq: number, kind: string, body: Record<string, unknown>): string {
  const data = {
    v: 3,
    conversation_id: CONVERSATION,
    turn_id: turn,
    seq,
    at: `2026-10-24T09:41:0${seq}.0Z`,
    kind,
    ...body,
  };
  return `id: ${turn}.${seq}\nevent: ${kind}\ndata: ${JSON.stringify(data)}\n\n`;
}

/** The `done` that ends `turn` for good. */
const completed = (turn: string, seq = 1) =>
  frame(turn, seq, "done", { done: { state: "completed", duration_ms: 10, steps: 0 } });

interface EngineOptions {
  /** How the engine answers the nth question, where not with a new turn. */
  question?: (n: number) => Response | Promise<Response> | null;
  /** How it answers a stop. */
  stop?: () => Response;
  /** The conversation, as a read of it answers. */
  transcript?: () => unknown;
  /** Settles when the engine answers the conversation's creation. */
  created?: Promise<void>;
}

/**
 * The engine: every request recorded, each question a new turn whose stream
 * stays open until the case writes to it.
 */
function engine(options: EngineOptions = {}) {
  const sent: { url: string; init: RequestInit }[] = [];
  const streams = new Map<string, ReadableStreamDefaultController<Uint8Array>>();
  let questions = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      sent.push({ url, init });
      const at = new URL(url);
      if (at.pathname === "/assistant/conversations" && init.method === "POST") {
        await options.created;
        const now = "2026-10-24T09:41:00Z";
        return json(
          {
            conversation: {
              id: CONVERSATION,
              title: "",
              created_at: now,
              updated_at: now,
              last_activity_at: now,
            },
          },
          201,
        );
      }
      if (at.pathname.endsWith("/turns")) {
        questions += 1;
        const answer = options.question?.(questions) ?? null;
        if (answer) return answer;
        const turn = questions === 1 ? FIRST_TURN : SECOND_TURN;
        return json({ turn_id: turn, stream_url: streamOf(turn), after_seq: 0 }, 202);
      }
      if (at.pathname.endsWith("/stop")) {
        return options.stop?.() ?? json({ state: "stopped" });
      }
      if (at.pathname.endsWith("/stream")) {
        const turn = at.searchParams.get("turn")!;
        return new Response(
          new ReadableStream<Uint8Array>({ start: (c) => void streams.set(turn, c) }),
          { status: 200, headers: { "Content-Type": "text/event-stream" } },
        );
      }
      if (at.pathname === `/assistant/conversations/${CONVERSATION}` && options.transcript) {
        return json(options.transcript());
      }
      return json({ error: "not_found" }, 404);
    }),
  );
  const questionsSent = () =>
    sent
      .filter((r) => new URL(r.url).pathname.endsWith("/turns"))
      .map((r) => (JSON.parse(String(r.init.body)) as { input: { text: string } }).input.text);
  /** Write frames to `turn`'s stream, once the drawer reads it. */
  const write = async (turn: string, text: string) => {
    await waitFor(() => expect(streams.has(turn)).toBe(true));
    await act(async () => {
      streams.get(turn)!.enqueue(new TextEncoder().encode(text));
    });
  };
  return { sent, questionsSent, write };
}

function mount(onClose: () => void = () => {}) {
  const store = new Store();
  store.applyOrg(withDerived({ name: "Nimbus", roles: [] }));
  const socket = new LiveSocket(store);
  (socket as unknown as { query: () => Promise<unknown> }).query = () => Promise.resolve({});
  return render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <FrameReadings>
          <ToastProvider>
            <LayerHost>
              <AppAnnouncer />
              <Drawer
                unavailable={null}
                model={null}
                attach={null}
                admin={false}
                onClose={onClose}
                initialFocus="composer"
                name="Ada Lovelace"
                shape="column"
              />
            </LayerHost>
          </ToastProvider>
        </FrameReadings>
      </Router>
    </ClientContext.Provider>,
  );
}

const box = () => screen.getByRole("textbox", { name: "Ask Crewlet" }) as HTMLTextAreaElement;

async function ask(text: string) {
  fireEvent.change(box(), { target: { value: text } });
  await act(async () => {
    fireEvent.keyDown(box(), { key: "Enter" });
  });
}

/** The waiting message's bubble, or null. */
const waiting = () => screen.queryByRole("article", { name: "Your waiting message" });

/** Ask a first question, and wait until its answer is at work. */
async function answering(onClose?: () => void) {
  const drawn = mount(onClose);
  await ask("Draft the release checklist");
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("thinking"));
  return drawn;
}

test("a follow-up sent while an answer runs waits in the thread, and goes once the answer ends", async () => {
  const engineNow = engine();
  await answering();

  await ask(FOLLOW_UP);
  // KEPT, NOT POSTED: the answer still holds the conversation.
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist"]);
  const bubble = waiting()!;
  expect(bubble.textContent).toContain(FOLLOW_UP);
  expect(bubble.textContent).toContain("Sends when the current answer ends");
  expect(box().value).toBe("");
  // THE ANSWER STILL READS AS AT WORK: no refusal stands after it.
  expect(screen.queryByText(/still running/)).toBeNull();
  expect(screen.getByRole("button", { name: "Stop answering" })).toBeDefined();

  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP]),
  );
  await waitFor(() => expect(conversation().turns[1]?.id).toBe(SECOND_TURN));
  expect(waiting()).toBeNull();
});

test("a second message joins the waiting one in order, and one that cannot fit stays in the box", async () => {
  const engineNow = engine();
  await answering();

  await ask("First, the checklist");
  await ask("then the release notes");
  expect(waiting()!.textContent).toContain("First, the checklist\n\nthen the release notes");

  // TOO LONG TO JOIN: the words stay in the box, and Send says why.
  const long = "x".repeat(ASSISTANT_INPUT_MAX_RUNES - 10);
  await ask(long);
  expect(box().value).toBe(long);
  expect(screen.getByRole("button", { name: "Send" }).getAttribute("aria-disabled")).toBe("true");

  fireEvent.change(box(), { target: { value: "" } });
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(engineNow.questionsSent()).toHaveLength(2));
  expect(engineNow.questionsSent()[1]).toBe("First, the checklist\n\nthen the release notes");
});

test("a waiting message never answers the change its turn waits on, and goes past it only when asked", async () => {
  const engineNow = engine();
  await answering();
  await ask(FOLLOW_UP);

  // THE TURN PARKS ON A CHANGE FOR THE PERSON: the message stays waiting, and
  // nothing is approved, declined, stopped or asked on its behalf.
  await engineNow.write(FIRST_TURN, PARKS);
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("awaiting_approval"));
  const decided = () =>
    engineNow.sent.filter((r) => /\/(approve|decline|stop)$/.test(new URL(r.url).pathname));
  expect(engineNow.questionsSent()).toHaveLength(1);
  expect(decided()).toEqual([]);
  const bubble = waiting()!;
  expect(within(bubble).queryByRole("button", { name: "Stop and send now" })).toBeNull();

  // SEND NOW goes past the waiting turn, as a new question does; the change
  // stays the person's to decide.
  await act(async () => {
    fireEvent.click(within(bubble).getByRole("button", { name: "Send now" }));
  });
  await waitFor(() => expect(engineNow.questionsSent()).toEqual([expect.any(String), FOLLOW_UP]));
  expect(decided()).toEqual([]);
});

test("Stop and send now stops the answer, then sends the waiting message", async () => {
  const engineNow = engine();
  await answering();
  await ask(FOLLOW_UP);

  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Stop and send now" }));
  });
  await waitFor(() => expect(engineNow.questionsSent()).toHaveLength(2));
  const paths = engineNow.sent.map((r) => new URL(r.url).pathname);
  const stopped = paths.findIndex((p) => p === `/assistant/turns/${FIRST_TURN}/stop`);
  expect(stopped).toBeGreaterThan(-1);
  expect(stopped).toBeLessThan(paths.lastIndexOf(`/assistant/conversations/${CONVERSATION}/turns`));
  expect(conversation().turns[0]?.phase).toBe("stopped");
  expect(engineNow.questionsSent()[1]).toBe(FOLLOW_UP);
});

test("a stop the engine refuses leaves the message waiting", async () => {
  const engineNow = engine({ stop: () => json({ error: "unavailable" }, 503) });
  await answering();
  await ask(FOLLOW_UP);

  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Stop and send now" }));
  });
  await waitFor(() =>
    expect(engineNow.sent.some((r) => new URL(r.url).pathname.endsWith("/stop"))).toBe(true),
  );
  await act(async () => {});
  expect(engineNow.questionsSent()).toHaveLength(1);
  expect(waiting()).not.toBeNull();
});

test("Cancel removes the waiting message, which is never sent", async () => {
  const engineNow = engine();
  await answering();
  await ask(FOLLOW_UP);

  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Cancel the waiting message" }));
  });
  expect(waiting()).toBeNull();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));
  await act(async () => {});
  expect(engineNow.questionsSent()).toHaveLength(1);
});

test("an edit changes the words that go, and the message waits while it is open", async () => {
  const engineNow = engine();
  await answering();
  await ask(FOLLOW_UP);

  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Edit" }));
  });
  const field = screen.getByRole("textbox", { name: "Your waiting message" });
  fireEvent.change(field, { target: { value: "Create the app on the Apps page" } });

  // THE ANSWER ENDS MID-EDIT: nothing goes until the person saves.
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));
  await act(async () => {});
  expect(engineNow.questionsSent()).toHaveLength(1);

  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
  });
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual([
      "Draft the release checklist",
      "Create the app on the Apps page",
    ]),
  );
});

/** The conversation as another tab left it: its own question's answer still running. */
const runningElsewhere = (open: boolean) => () => {
  const at = "2026-10-24T09:41:00Z";
  return {
    conversation: {
      id: CONVERSATION,
      title: "Release",
      created_at: at,
      updated_at: at,
      last_activity_at: at,
    },
    messages: [
      {
        id: "m1",
        turn_id: FIRST_TURN,
        role: "user",
        text: "Draft the release checklist",
        created_at: at,
      },
      {
        id: "m2",
        turn_id: ELSEWHERE_TURN,
        role: "user",
        text: "Asked in another tab",
        created_at: at,
      },
    ],
    steps: [],
    cards: [],
    open_turn: open
      ? {
          turn_id: ELSEWHERE_TURN,
          state: "running",
          stream_url: streamOf(ELSEWHERE_TURN),
          after_seq: 0,
        }
      : null,
    audit_reads: [],
    turns: [
      { turn_id: FIRST_TURN, state: "completed" },
      { turn_id: ELSEWHERE_TURN, state: open ? "running" : "completed" },
    ],
  };
};

const TURN_RUNNING = {
  error: "assistant_turn_running",
  message: "Ask Crewlet is still working on this conversation.",
};

const turnRunning = () => json(TURN_RUNNING, 409);

/** The same refusal as something in front of the engine writes it: no mark of the engine's. */
const gatewayTurnRunning = () =>
  new Response(JSON.stringify(TURN_RUNNING), {
    status: 409,
    headers: { "Content-Type": "application/json" },
  });

test("an answer started elsewhere turns the message into the waiting one, sent when that answer ends", async () => {
  const engineNow = engine({
    question: (n) => (n === 2 ? turnRunning() : null),
    transcript: runningElsewhere(true),
  });
  await answering();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));

  // THE ENGINE SAYS AN ANSWER RUNS that this tab never saw: the words wait,
  // and the conversation is read again to follow that answer.
  await ask(FOLLOW_UP);
  await waitFor(() => expect(waiting()).not.toBeNull());
  expect(screen.queryByText(/still running/)).toBeNull();
  await waitFor(() =>
    expect(conversation().turns.map((t) => t.id)).toEqual([FIRST_TURN, ELSEWHERE_TURN]),
  );
  expect(engineNow.questionsSent()).toHaveLength(2);

  await engineNow.write(ELSEWHERE_TURN, completed(ELSEWHERE_TURN));
  await waitFor(() => expect(engineNow.questionsSent()).toHaveLength(3));
  expect(engineNow.questionsSent()[2]).toBe(FOLLOW_UP);
  expect(waiting()).toBeNull();
});

test("an engine that keeps refusing with no answer in view is asked twice at most", async () => {
  const engineNow = engine({
    // A LOOP IS HELD AT ITS FIFTH QUESTION, so the case fails rather than spins.
    question: (n) => (n > 4 ? new Promise<Response>(() => {}) : n >= 2 ? turnRunning() : null),
    transcript: runningElsewhere(false),
  });
  await answering();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));

  await ask(FOLLOW_UP);
  await waitFor(() => expect(waiting()?.textContent).toContain("Not sent yet"));
  await act(async () => {});
  // The person's send, and one more once the conversation showed no answer.
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP, FOLLOW_UP]);
  expect(within(waiting()!).getByRole("button", { name: "Send now" })).toBeDefined();
});

// A GATEWAY'S ANSWER NAMING AN ANSWER RUNNING IS NO WORD OF THE ENGINE'S
// ([RestError.unanswered]), and the question may have landed: it is never
// kept to go again by itself, and stands as a question nobody answered after
// the turn another tab began, which the read made for it draws, holding no
// turn in its words. Mutation: keep it on the code alone, and it waits and is
// sent twice.
test("a gateway's refusal naming an answer running keeps nothing to send again", async () => {
  const engineNow = engine({
    question: (n) => (n === 2 ? gatewayTurnRunning() : null),
    transcript: runningElsewhere(false),
  });
  await answering();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));

  await ask(FOLLOW_UP);
  await waitFor(() =>
    expect(conversation().turns.map((t) => [t.id, t.phase])).toEqual([
      [FIRST_TURN, "completed"],
      [ELSEWHERE_TURN, "completed"],
      ["", "refused"],
    ]),
  );
  expect(conversation().turns.at(-1)?.refusal?.code).toBe("");
  expect(
    screen.getByText("The question could not be sent. Check your connection and try again."),
  ).toBeDefined();
  expect(waiting()).toBeNull();
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP]);
});

// A PLAN'S QUESTION A GATEWAY TURNED AWAY NAMING AN ANSWER RUNNING is no word
// of the engine's either ([RestError.unanswered]), and may have landed: it
// stays in the thread, the plan's, as a question nobody answered after the
// turn another tab began, where the read made for it holds none about its
// step, and hands the plan no code to ask it again on. Mutation: withdraw it
// on the code alone, and it leaves the thread.
test("a gateway's refusal naming an answer running leaves a plan's question in the thread", async () => {
  const engineNow = engine({
    question: (n) => (n === 2 ? gatewayTurnRunning() : null),
    transcript: runningElsewhere(false),
  });
  await answering();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));

  let refused: SendRefusal | null = null;
  await act(async () => {
    refused = await send("", null, [], "ask", undefined, PREPARE_NEXT);
  });
  expect(refused).toMatchObject({
    code: "",
    sentence: "The question could not be sent. Check your connection and try again.",
  });
  await waitFor(() =>
    expect(conversation().turns.map((t) => [t.id, t.phase])).toEqual([
      [FIRST_TURN, "completed"],
      [ELSEWHERE_TURN, "completed"],
      ["", "refused"],
    ]),
  );
  expect(conversation().turns.at(-1)?.refusal?.code).toBe("");
  expect(conversation().turns.at(-1)?.asked).toEqual(PREPARE_NEXT.asked);
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", ""]);
});

// THE STORE SENDS IT, NOT THE PANEL: a reader who closes the panel mid answer
// still has their message go. Mutation: send it from the panel's own effect.
test("the waiting message goes once the answer ends with the panel closed", async () => {
  const engineNow = engine();
  const drawn = await answering();
  await ask(FOLLOW_UP);
  drawn.unmount();

  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP]),
  );
});

// Mutation: key the message by the conversation's id alone, and it is lost
// once the first question creates the conversation.
test("a message sent before the conversation exists waits in it once it does", async () => {
  let create: () => void = () => {};
  const engineNow = engine({ created: new Promise<void>((done) => (create = done)) });
  mount();
  await ask("Draft the release checklist");
  await ask(FOLLOW_UP);
  expect(waiting()).not.toBeNull();

  await act(async () => create());
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("thinking"));
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist"]);
  expect(waiting()).not.toBeNull();

  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP]),
  );
});

// Mutation: drop the waiting message as the tab leaves its conversation.
test("a waiting message stays with its conversation, and goes on return once its answer ended", async () => {
  const at = "2026-10-24T09:41:00Z";
  const engineNow = engine({
    transcript: () => ({
      conversation: {
        id: CONVERSATION,
        title: "Release",
        created_at: at,
        updated_at: at,
        last_activity_at: at,
      },
      messages: [
        {
          id: "m1",
          turn_id: FIRST_TURN,
          role: "user",
          text: "Draft the release checklist",
          created_at: at,
        },
      ],
      steps: [],
      cards: [],
      open_turn: null,
      audit_reads: [],
      turns: [{ turn_id: FIRST_TURN, state: "completed" }],
    }),
  });
  await answering();
  await ask(FOLLOW_UP);

  await act(async () => newConversation());
  expect(waiting()).toBeNull();
  expect(engineNow.questionsSent()).toHaveLength(1);

  await act(async () => {
    await openConversation(CONVERSATION);
  });
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP]),
  );
});

// A HAND-OFF WAITS ON THE PERSON IN THE BROWSER: the message never answers it,
// and no stop is offered, which would end the run they are in the middle of.
test("a waiting message never answers a hand-off its turn waits on", async () => {
  const engineNow = engine();
  await answering();
  await ask(FOLLOW_UP);

  await engineNow.write(
    FIRST_TURN,
    frame(FIRST_TURN, 1, "step", {
      step: {
        step_id: "8c43d23b-4619-5a58-9dc7-669a69af9611",
        index: 1,
        tool: "browser_handoff",
        label: "Sign in to the vendor",
        state: "waiting",
        started_at: "2026-10-24T09:41:00Z",
      },
    }) +
      frame(FIRST_TURN, 2, "done", {
        done: { state: "waiting_for_approval", duration_ms: 10, steps: 1 },
      }),
  );
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("browsing"));
  await act(async () => {});
  expect(engineNow.questionsSent()).toHaveLength(1);
  expect(engineNow.sent.filter((r) => /\/(approve|decline|stop)$/.test(r.url))).toEqual([]);
  expect(within(waiting()!).queryByRole("button", { name: "Stop and send now" })).toBeNull();

  // SENDING PAST IT ENDS THE RUN (the engine supersedes the turn), so the
  // button says so, and pressing it is the person's own choice.
  await act(async () => {
    fireEvent.click(
      within(waiting()!).getByRole("button", { name: "End the browser run and send" }),
    );
  });
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP]),
  );
  expect(engineNow.sent.filter((r) => /\/(approve|decline|stop)$/.test(r.url))).toEqual([]);
});

test("Send now names what it ends: a plan step's run, a site's run, or nothing", () => {
  const handoff = (browser: boolean): TurnEvent[] => [
    {
      type: "send",
      key: "k1",
      text: "",
      page: null,
      attachments: [],
      mode: "ask",
      at: "2026-10-24T09:41:00Z",
      ...(browser
        ? { browser: { plan_id: "77777777-7777-4777-8777-777777777777", step: "keys" } }
        : {}),
    },
    { type: "accepted", key: "k1", turnId: FIRST_TURN, afterSeq: 0 },
    {
      type: "frame",
      frame: JSON.parse(
        frame(FIRST_TURN, 1, "step", {
          step: {
            step_id: "8c43d23b-4619-5a58-9dc7-669a69af9611",
            index: 1,
            tool: "browser_handoff",
            label: "Sign in",
            state: "waiting",
            started_at: "2026-10-24T09:41:00Z",
          },
        }).split("data: ")[1]!,
      ),
    },
  ];
  const turnOf = (events: TurnEvent[]) => openTurn(events.reduce(reduce, EMPTY));
  expect(sendNowLabel(turnOf(handoff(true)))).toBe("End the step and send");
  expect(sendNowLabel(turnOf(handoff(false)))).toBe("End the browser run and send");
  expect(sendNowLabel(null)).toBe("Send now");
});

// THE EDITOR'S ESCAPE IS ITS OWN: it closes the edit, never the panel.
test("Escape in the waiting message's editor cancels the edit and leaves the panel open", async () => {
  const onClose = vi.fn();
  engine();
  await answering(onClose);
  await ask(FOLLOW_UP);

  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Edit" }));
  });
  const field = screen.getByRole("textbox", { name: "Your waiting message" });
  fireEvent.change(field, { target: { value: "Something else" } });
  await act(async () => {
    fireEvent.keyDown(field, { key: "Escape" });
  });
  expect(screen.queryByRole("textbox", { name: "Your waiting message" })).toBeNull();
  expect(waiting()!.textContent).toContain(FOLLOW_UP);
  expect(onClose).not.toHaveBeenCalled();
});

// A TURN'S PAGE AND THE OUTLINE OF THE SCREEN READ AS IT IS SENT ARE OF ONE
// PAGE: a message sent after the person moved on goes with none. Mutation:
// send it with the page it was queued on.
test("a waiting message goes with its page only while that page is still on screen", async () => {
  const engineNow = engine();
  setFramePage({
    screen: "worklet-tasks",
    title: "Worklet › Tasks",
    path: ["worklet", "tasks"],
    params: {},
    query: {},
  });
  await answering();
  await ask(FOLLOW_UP);
  expect(waiting()!.textContent).toContain("Worklet › Tasks");

  act(() =>
    setFramePage({ screen: "inbox", title: "Inbox", path: ["inbox"], params: {}, query: {} }),
  );
  expect(waiting()!.textContent).not.toContain("Worklet › Tasks");
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(engineNow.questionsSent()).toHaveLength(2));
  const asked = engineNow.sent.filter((r) => new URL(r.url).pathname.endsWith("/turns"));
  expect(JSON.parse(String(asked[0]!.init.body)).page_context).toMatchObject({
    screen: "worklet-tasks",
  });
  expect(JSON.parse(String(asked[1]!.init.body)).page_context).toBeNull();
});

// THE MESSAGE WAITING BEHIND A REFUSED ONE is joined to it before the refused
// one leaves the thread, so neither goes alone, twice or out of order.
// Mutation: withdraw the refused message before the two are joined.
test("a 409 while a second message waits sends both once, in order, after the answer elsewhere ends", async () => {
  let refuse: (answer: Response) => void = () => {};
  const engineNow = engine({
    question: (n) => (n === 2 ? new Promise<Response>((done) => (refuse = done)) : null),
    transcript: runningElsewhere(true),
  });
  await answering();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));

  await ask("First message");
  await ask("Second message");
  await act(async () => refuse(turnRunning()));
  await waitFor(() =>
    expect(conversation().turns.map((t) => t.id)).toEqual([FIRST_TURN, ELSEWHERE_TURN]),
  );
  await act(async () => {});
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", "First message"]);
  expect(waiting()!.textContent).toContain("First message\n\nSecond message");

  await engineNow.write(ELSEWHERE_TURN, completed(ELSEWHERE_TURN));
  await waitFor(() => expect(engineNow.questionsSent()).toHaveLength(3));
  expect(engineNow.questionsSent()[2]).toBe("First message\n\nSecond message");
});

// THE TWO-SEND CAP HOLDS with a message waiting behind the refused one.
test("an engine that keeps refusing is asked at most twice more, with a message waiting behind", async () => {
  let refuse: (answer: Response) => void = () => {};
  const engineNow = engine({
    question: (n) =>
      n === 2
        ? new Promise<Response>((done) => (refuse = done))
        : n > 5
          ? new Promise<Response>(() => {})
          : n > 2
            ? turnRunning()
            : null,
    transcript: runningElsewhere(false),
  });
  await answering();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));

  await ask("First message");
  await ask("Second message");
  await act(async () => refuse(turnRunning()));
  await waitFor(() => expect(waiting()?.textContent).toContain("Not sent yet"));
  await act(async () => {});
  expect(engineNow.questionsSent()).toEqual([
    "Draft the release checklist",
    "First message",
    "First message\n\nSecond message",
  ]);
});

// AN EDIT LEFT OPEN IS STILL AN EDIT: closing the panel never sends the words
// being changed, and the editor is back, with them, when it opens again.
// Mutation: let the editor's unmount release the hold.
test("a panel closed mid-edit sends nothing, and opens again on the edit", async () => {
  const engineNow = engine();
  const drawn = await answering();
  await ask(FOLLOW_UP);
  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Edit" }));
  });
  fireEvent.change(screen.getByRole("textbox", { name: "Your waiting message" }), {
    target: { value: "Changed words" },
  });
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));

  drawn.unmount();
  await act(async () => {});
  expect(engineNow.questionsSent()).toHaveLength(1);

  mount();
  const field = screen.getByRole("textbox", {
    name: "Your waiting message",
  }) as HTMLTextAreaElement;
  expect(field.value).toBe("Changed words");
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
  });
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", "Changed words"]),
  );
});

// THE CONVERSATION GETTING ITS ID IS NO NEW MESSAGE: the editor the person is
// typing in stays as it is, and Save sends what they typed. Mutation: key the
// bubble by the conversation's id, and the editor is drawn again from scratch.
test("an edit open while the conversation is created stays open, and Save sends its words", async () => {
  let create: () => void = () => {};
  const engineNow = engine({ created: new Promise<void>((done) => (create = done)) });
  mount();
  await ask("Draft the release checklist");
  await ask(FOLLOW_UP);
  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Edit" }));
  });
  const field = screen.getByRole("textbox", { name: "Your waiting message" });
  fireEvent.change(field, { target: { value: "Create the app on the Apps page" } });

  await act(async () => create());
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("thinking"));
  const after = screen.getByRole("textbox", {
    name: "Your waiting message",
  }) as HTMLTextAreaElement;
  expect(after).toBe(field);
  expect(after.value).toBe("Create the app on the Apps page");

  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));
  await act(async () => {});
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist"]);
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
  });
  await waitFor(() =>
    expect(engineNow.questionsSent()).toEqual([
      "Draft the release checklist",
      "Create the app on the Apps page",
    ]),
  );
});

// THE WORDS OF AN EDIT GO WHERE THE MESSAGE GOES, even when the tab leaves
// the conversation before it exists. Mutation: keep them in the editor until
// it closes, after the message has already gone back to the box.
test("an edit left as its conversation fails to be created goes back in the box as typed", async () => {
  let fail: (reason: Error) => void = () => {};
  engine({ created: new Promise<void>((_, rejected) => (fail = rejected)) });
  mount();
  await ask("Draft the release checklist");
  await ask(FOLLOW_UP);
  await act(async () => {
    fireEvent.click(within(waiting()!).getByRole("button", { name: "Edit" }));
  });
  fireEvent.change(screen.getByRole("textbox", { name: "Your waiting message" }), {
    target: { value: "Create the app on the Apps page" },
  });

  await act(async () => newConversation());
  await act(async () => fail(new Error("the engine could not be reached")));
  await waitFor(() => expect(box().value).toBe("Create the app on the Apps page"));
});

// AN EDIT WITH NO WORDS IN IT IS NO MESSAGE TO HAND BACK: the message goes
// back with its own words, never as an empty box. Mutation: hand back the
// edit's words whatever they hold.
for (const [name, typed] of [
  ["emptied", ""],
  ["left with only spaces", "  \n "],
] as const) {
  test(`an edit ${name} as its conversation fails to be created goes back as the message`, async () => {
    let fail: (reason: Error) => void = () => {};
    engine({ created: new Promise<void>((_, rejected) => (fail = rejected)) });
    mount();
    await ask("Draft the release checklist");
    await ask(FOLLOW_UP);
    await act(async () => {
      fireEvent.click(within(waiting()!).getByRole("button", { name: "Edit" }));
    });
    fireEvent.change(screen.getByRole("textbox", { name: "Your waiting message" }), {
      target: { value: typed },
    });

    await act(async () => newConversation());
    await act(async () => fail(new Error("the engine could not be reached")));
    await waitFor(() => expect(box().value).toBe(FOLLOW_UP));
  });
}

// A MESSAGE WAITING IN A CONVERSATION THAT NEVER CAME TO BE goes back in the
// box with the reason, never dropped. Mutation: drop it when the creation fails.
test("a waiting message whose conversation could not be created goes back in the box", async () => {
  let fail: (reason: Error) => void = () => {};
  engine({ created: new Promise<void>((_, rejected) => (fail = rejected)) });
  mount();
  await ask("Draft the release checklist");
  await ask(FOLLOW_UP);
  expect(waiting()).not.toBeNull();

  await act(async () => newConversation());
  await act(async () => fail(new Error("the engine could not be reached")));
  await waitFor(() => expect(box().value).toBe(FOLLOW_UP));
  // SAID ABOVE THE BOX, as well as to the announcer.
  expect(screen.getAllByText(/could not be started/).length).toBeGreaterThan(1);
});

// A REFUSAL NEVER HIDES THE ANSWER STILL RUNNING: a plan's own question the
// engine refuses goes back to the plan, the answer still reads as at work, and
// the waiting message is not sent into it. Mutation: read the open turn from
// the last turn alone, refusals included.
test("a plan's question refused while an answer runs leaves the answer open and the message waiting", async () => {
  const engineNow = engine({ question: (n) => (n === 2 ? turnRunning() : null) });
  await answering();
  await ask(FOLLOW_UP);

  let refused: string | null = null;
  await act(async () => {
    refused = (await send("", null, [], "ask", undefined, PREPARE_NEXT))?.sentence ?? null;
  });
  expect(refused).toMatch(/still running/);
  await act(async () => {});
  expect(openTurn(conversation())?.id).toBe(FIRST_TURN);
  expect(screen.getByRole("button", { name: "Stop answering" })).toBeDefined();
  // THE PLAN'S QUESTION IS SENT AS THE STEP IT NAMES, in no words of its own.
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", ""]);

  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(engineNow.questionsSent()).toHaveLength(3));
  expect(engineNow.questionsSent()[2]).toBe(FOLLOW_UP);
});

// ONLY AN ANSWER THE ENGINE ACCEPTED explains why it refused the waiting
// message: a question of the tab's own still on its way (a brief, a plan's
// step) may be refused too, and then the message stays as it was. Mutation:
// arm the message on any open turn, a question still on its way included.
test("a brief the engine refuses sends no waiting message it already refused twice", async () => {
  const engineNow = engine({
    // A LOOP IS HELD AT ITS SEVENTH QUESTION, so the case fails rather than spins.
    question: (n) => (n > 6 ? new Promise<Response>(() => {}) : n >= 2 ? turnRunning() : null),
    transcript: runningElsewhere(false),
  });
  await answering();
  await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
  await waitFor(() => expect(conversation().turns[0]?.phase).toBe("completed"));
  await ask(FOLLOW_UP);
  await waitFor(() => expect(waiting()?.textContent).toContain("Not sent yet"));
  await act(async () => {});
  expect(engineNow.questionsSent()).toEqual(["Draft the release checklist", FOLLOW_UP, FOLLOW_UP]);

  let refusal: string | null = null;
  await act(async () => {
    refusal = (await send("Brief me on this page", null, [], "brief"))?.code ?? null;
  });
  expect(refusal).toBe("assistant_turn_running");
  await act(async () => {});
  expect(engineNow.questionsSent()).toEqual([
    "Draft the release checklist",
    FOLLOW_UP,
    FOLLOW_UP,
    "Brief me on this page",
  ]);
  expect(waiting()?.textContent).toContain("Not sent yet");
});

// THE BROWSER PAGE GOES ONLY ONCE ADDED (ADR-0187): a question names the site
// in front of the app's browser, and carries its page only while the
// "Browser:" chip is on it. A waiting message goes with the chip as last set,
// and the tab in front leaving the site (for another, a page the app
// withholds, or a closed browser) takes the chip off for good. Mutation: send
// the page with no chip, join a waiting message with its first chip, or keep
// the chip through any of those, and this fails.
test("the browser page goes with a question only once added, and only while its site stays in front", async () => {
  const engineNow = engine();
  const browserSent = (n: number) =>
    JSON.parse(
      String(
        engineNow.sent.filter((r) => new URL(r.url).pathname.endsWith("/turns"))[n]!.init.body,
      ),
    ).browser_context;
  const docs = { open: true, url: "https://docs.example.com/a?q=1", title: "Docs", scopeId: null };
  const addDocs = () =>
    screen.getByRole("button", {
      name: "Add the browser page on docs.example.com to this question",
    });
  act(() => noteFront(docs));
  try {
    await answering();
    expect(browserSent(0)).toEqual({ open: true, site: "docs.example.com" });

    await ask("First, the checklist");
    fireEvent.click(addDocs());
    expect(screen.getByText("Browser: docs.example.com")).toBeTruthy();
    await ask("then the release notes");
    await engineNow.write(FIRST_TURN, completed(FIRST_TURN));
    await waitFor(() => expect(engineNow.questionsSent()).toHaveLength(2));
    expect(browserSent(1)).toEqual({
      open: true,
      site: "docs.example.com",
      page: { url: "https://docs.example.com/a", title: "Docs" },
    });

    act(() => noteFront({ ...docs, url: "https://other.example.com/", title: "Other" }));
    expect(screen.queryByText("Browser: docs.example.com")).toBeNull();
    act(() => noteFront(docs));
    expect(screen.queryByText("Browser: docs.example.com")).toBeNull();
    for (const away of [{ url: null, title: null }, { open: false }]) {
      fireEvent.click(addDocs());
      expect(screen.getByText("Browser: docs.example.com")).toBeTruthy();
      act(() => noteFront({ ...docs, ...away }));
      act(() => noteFront(docs));
      expect(screen.queryByText("Browser: docs.example.com"), JSON.stringify(away)).toBeNull();
    }
    fireEvent.click(addDocs());
    fireEvent.click(
      screen.getByRole("button", {
        name: "Remove the browser page on docs.example.com from this question",
      }),
    );
    expect(screen.queryByText("Browser: docs.example.com")).toBeNull();
    expect(addDocs()).toBeTruthy();
  } finally {
    resetFrontForTest();
  }
});
