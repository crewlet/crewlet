/**
 * A thread pane: its root, its replies, who a reply reaches, and following.
 *
 * THE INVARIANTS: a reader follows a thread they started, replied in or were
 * named in without a mark, and a mark by hand decides either way; Follow is
 * drawn for every reader and held with why (`app/writeGate.test.tsx` names
 * this suite for `Thread.tsx`), and writes the reader's own mark.
 */

import { act, cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { ADA, actEngine, applied, type Pressed } from "~/test/chat.tsx";
import { LIVE_REFETCH_MS } from "~/lib/chatLive.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import type { Store } from "~/protocol/index.ts";
import { CHAT_ORG, SERVED, WRITE_READERS, heldWith } from "~/test/chatAccess.ts";

import { mountInFrame } from "./frameKit.tsx";
import { ThreadPane, follows } from "./Thread.tsx";

const ROOM = "room-1";

const view = (id: string, author: string, extra: Record<string, unknown> = {}) => ({
  message: {
    v: 1,
    id,
    channel_id: ROOM,
    author,
    author_kind: "human",
    body: `said ${id}`,
    created_at: "2026-10-30T09:00:00Z",
    ...extra,
  },
  channel_seq: 1,
  position: SERVED.position,
});

const ROOT = view("m-1", "bo");
const THREAD = {
  ...SERVED,
  channel_id: ROOM,
  root: {
    ...ROOT,
    thread: {
      replies: 2,
      last_reply_at: "",
      last_reply_position: 0,
      repliers: ["ops"],
      replier_count: 1,
    },
  },
  replies: [view("m-2", "ops", { thread_root: "m-1" }), view("m-3", "ops", { thread_root: "m-1" })],
  participants: ["bo", "ops"],
};

const DETAIL = {
  ...SERVED,
  channel: { v: 1, id: ROOM, kind: "public", name: "launch", created_at: "2026-10-01T00:00:00Z" },
  revision: 1,
  message_seq: 3,
  member: true,
  members: [],
};

let presses: Pressed[];
let answers: Record<string, unknown>;

beforeEach(() => {
  presses = actEngine((tool) =>
    tool === "reply_in_thread" ? applied(tool, { message_id: "m-4" }) : applied(tool, {}),
  );
  answers = {
    chat_channel: DETAIL,
    chat_thread: THREAD,
    chat_channels: {
      ...SERVED,
      read_state: true,
      waiting: [],
      waiting_capped: false,
      channels: [],
    },
  };
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

function open(viewer: Record<string, unknown> = ADA) {
  const mounted = mountInFrame(<ThreadPane room={ROOM} root="m-1" onClose={() => {}} />, {
    hash: `#/chatlet/${ROOM}?pane=thread:${ROOM}:m-1`,
    viewer,
    answers: answers as never,
  });
  act(() => mounted.store.applyOrg(CHAT_ORG as never));
  return mounted;
}

describe("who follows a thread", () => {
  const root = ROOT as never;
  test.each([
    [
      "the reader started it",
      { ...ROOT, message: { ...ROOT.message, author: "ada" } },
      [],
      [],
      true,
    ],
    ["the reader replied in it", ROOT, ["ada"], [], true],
    ["the reader was named in a reply", ROOT, [], [view("m-2", "bo", { mentions: ["ada"] })], true],
    ["none of those", ROOT, ["bo"], [], false],
  ] as const)("%s: %s", (_, rootView, participants, replies, expected) => {
    expect(follows(null, "m-1", "ada", rootView as never, participants, replies as never)).toBe(
      expected,
    );
  });

  test("a mark by hand decides either way", () => {
    const unfollowed = {
      threads: [{ channel_id: ROOM, root_id: "m-1", following: false, at: "" }],
    };
    expect(follows(unfollowed as never, "m-1", "ada", root, ["ada"], [])).toBe(false);
    const followed = { threads: [{ channel_id: ROOM, root_id: "m-1", following: true, at: "" }] };
    expect(follows(followed as never, "m-1", "ada", root, [], [])).toBe(true);
  });
});

describe("the pane", () => {
  // WHO A REPLY REACHES IS THE KIT'S RECEIPT: their faces, and their names in
  // its name and tooltip, never a sentence under the box. Mutation: put the
  // sentence back.
  test("draws the root, the reply count, and who a reply reaches", async () => {
    open();
    expect(await screen.findByText("said m-1")).toBeTruthy();
    expect(screen.getByText("2 replies")).toBeTruthy();
    const receipt = screen.getByRole("button", { name: "Replies reach Bo Chen and Ops Agent" });
    expect(receipt.closest(".chat-pane-note")!.textContent).not.toContain("Replies reach");
    expect(receipt.querySelector(".crewlet-avatar-stack")).not.toBeNull();
  });

  test("Follow writes the reader's own mark", async () => {
    open();
    fireEvent.click(await screen.findByRole("button", { name: /^follow$/i }));
    await waitFor(() => expect(presses).toHaveLength(1));
    expect(presses[0]).toMatchObject({
      tool: "mark_chat_read",
      args: { follow: [{ channel_id: ROOM, root_id: "m-1" }] },
    });
  });

  test.each(WRITE_READERS)("Follow is drawn for $who, held with why", async (reader) => {
    open(reader.viewer);
    await heldWith(await screen.findByRole("button", { name: /^follow$/i }), reader.reason);
  });
});

// A REPLY IS DRAWN ONCE. The pane draws the outbox's row for a reply on its
// way and must retire it when its own replies carry the message: the room's
// page no longer holds replies, so nothing else ever would, and the row stayed
// beside the real reply ("Sent. Waiting for this node to catch up.") until a
// reload. Mutation: read the pane's rows straight off the outbox and this
// goes red with two copies.
describe("a reply on its way", () => {
  function landed(store: Store) {
    answers.chat_thread = {
      ...THREAD,
      replies: [...THREAD.replies, view("m-4", "ada", { thread_root: "m-1", body: "on it" })],
    };
    store.applyChatChange({
      channel_id: ROOM,
      op: "post",
      op_id: "op-4",
      message_id: "m-4",
      channel_seq: 4,
      at: "2026-10-30T09:01:00Z",
      position: SERVED.position,
    } as never);
  }

  test("is drawn once the thread carries it, never beside it", async () => {
    const { store } = open();
    const box = (await screen.findByLabelText("Reply in the thread")) as HTMLTextAreaElement;
    fireEvent.change(box, { target: { value: "on it" } });
    const send = screen.getByRole("button", { name: /^send$/i });
    await waitFor(() => expect(send.getAttribute("aria-disabled")).not.toBe("true"));
    fireEvent.keyDown(box, { key: "Enter" });
    await screen.findByText(/Waiting for this node to catch up/);

    act(() => landed(store));
    await waitFor(() => expect(screen.queryByText(/Waiting for this node to catch up/)).toBeNull());
    expect(screen.getAllByText("on it")).toHaveLength(1);
  });
});

// A REPLY MOVES THE THREAD'S FIRST PAGE, and a move never gives up the read
// out: the replies that land while it is out are answered by one read after
// it, and that read lands. Given up at every window, a thread whose replies
// came faster than one read's round trip drew none of them until they
// stopped. The clock is faked, so every window is the case's own.
// Mutation: hand the first page to the pager's refresh, which asks it through
// `refetch`, and every window gives the read out up for another.
test("replies that land while the first page is out cost one read after it, and the page lands", async () => {
  const held: (() => void)[] = [];
  let hold = false;
  const { socket, store } = open();
  await screen.findByText("said m-3");
  const reads = () => socket.query.mock.calls.filter(([what]) => what === "chat_thread").length;
  socket.query.mockImplementation(async (what: string) => {
    if (what === "viewer") return structuredClone(ADA);
    if (what !== "chat_thread" || !hold) return answers[what] ?? {};
    const answer = answers.chat_thread;
    return new Promise((resolve) => held.push(() => resolve(answer)));
  });
  const before = reads();
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  try {
    hold = true;
    answers.chat_thread = {
      ...THREAD,
      replies: [...THREAD.replies, view("m-4", "ops", { thread_root: "m-1" })],
    };
    const reply = (seq: number) =>
      act(() =>
        store.applyChatChange({
          channel_id: ROOM,
          op: "post",
          op_id: `op-${seq}`,
          message_id: `m-${seq}`,
          thread_root: "m-1",
          channel_seq: seq,
          at: "2026-10-30T09:01:00Z",
          position: SERVED.position,
        } as never),
      );
    reply(4);
    for (let seq = 5; seq <= 9; seq++) {
      await act(() => vi.advanceTimersByTimeAsync(LIVE_REFETCH_MS - 50));
      reply(seq);
    }
    await act(() => vi.advanceTimersByTimeAsync(LIVE_REFETCH_MS));
    expect(reads() - before, "the first reply's read, still out through the burst").toBe(1);
    hold = false;
    await act(async () => held.shift()?.());
    await afterMicrotasks();
    expect(screen.getByText("said m-4"), "the read out lands").toBeTruthy();
    expect(reads() - before, "and one read after it, for the replies it was sent before").toBe(2);
  } finally {
    vi.useRealTimers();
  }
});

describe("who is writing a reply", () => {
  test("a person typing in this thread is said in the pane, and one typing in the room is not", async () => {
    const { store } = open();
    await screen.findByText("said m-2");
    act(() =>
      store.applyChatPresence({
        channel_id: ROOM,
        roster: true,
        upsert: [
          {
            session: "s-1",
            seat: "bo",
            kind: "human",
            activity: "editing",
            focus: { thread: "m-1" },
            at: "2026-01-01T00:00:00Z",
          },
          {
            session: "s-2",
            seat: "ops",
            kind: "human",
            activity: "editing",
            focus: {},
            at: "2026-01-01T00:00:00Z",
          },
        ],
        leave: [],
        truncated: false,
      } as never),
    );
    // BO IS REPLYING HERE; OPS IS TYPING IN THE ROOM, which is the room's line.
    await waitFor(() =>
      expect(document.querySelector(".chat-pane-foot")?.textContent).toMatch(/is typing/),
    );
    const said = document.querySelector(".chat-pane-foot")!.textContent ?? "";
    expect(said).toContain("Bo Chen is typing");
    expect(said).not.toMatch(/Ops[^.]*typing/i);
  });

  test("every agent writing a reply here is one line in the pane, with one region", async () => {
    // SIX AGENTS WERE SIX BLOCKS, a 36px face and two lines each. Now one line
    // names them, and the same line and region stand as they come and go.
    const { store } = open();
    await screen.findByText("said m-2");
    const working = (seats: string[], queued: string[] = []) =>
      act(() =>
        store.applyChatPresence({
          channel_id: ROOM,
          roster: true,
          upsert: [...seats, ...queued].map((seat) => ({
            session: `s-${seat}`,
            seat,
            kind: "agent",
            activity: "editing",
            focus: { thread: "m-1" },
            at: "2026-01-01T00:00:00Z",
            status: queued.includes(seat) ? "is queued behind its current task" : "is thinking...",
            ...(queued.includes(seat) ? { queued: true } : {}),
          })),
          leave: [],
          truncated: false,
        } as never),
      );
    const line = document.querySelector(".chat-pane-transcript .crewlet-working-line")!;
    const region = line.querySelector('[role="status"]')!;
    expect(region.textContent).toBe("");
    working(["ops"]);
    await waitFor(() => expect(region.textContent).toBe("Ops Agent is working."));
    expect(line.querySelector(".crewlet-working-line__verb")!.textContent).toBe("is thinking");
    working(["ops", "qa", "pm", "sre", "ux", "be"], ["cto"]);
    await waitFor(() =>
      expect(line.querySelector(".crewlet-working-line__others")?.textContent).toBe("and 4 others"),
    );
    expect(line.querySelector(".crewlet-working-line__names")!.textContent).toBe("Ops Agent, qa");
    expect(line.querySelector(".crewlet-working-line__queued")!.textContent).toBe("1 queued");
    expect(document.querySelectorAll(".chat-pane-transcript .crewlet-working-line")).toHaveLength(
      1,
    );
    expect(document.querySelectorAll(".chat-pane-transcript [role='status']")).toHaveLength(1);
    // Each agent's own phrase, on demand.
    fireEvent.click(screen.getByRole("button", { name: "Each agent at work" }));
    expect(
      screen.getByRole("list", { name: "Each agent at work" }).querySelectorAll("li"),
    ).toHaveLength(7);
    working([]);
    await waitFor(() => expect(region.textContent).toBe(""));
    expect(document.querySelector(".chat-pane-transcript .crewlet-working-line")).toBe(line);
  });

  test("typing a reply says so in this thread of the room", async () => {
    const { socket } = open();
    const box = (await screen.findByLabelText("Reply in the thread")) as HTMLTextAreaElement;
    fireEvent.change(box, { target: { value: "on it" } });
    expect(socket.typeInThread).toHaveBeenCalledWith(ROOM, "m-1", true);
  });
});

describe("the pane's rhythm", () => {
  test("the reply count leads its line, and the reply box follows the thread", async () => {
    open();
    const count = await screen.findByRole("separator", { name: "2 replies" });
    expect(count.getAttribute("data-divider")).toBe("count");
    // A SHORT THREAD keeps its box under its last reply: the panel's body flows.
    expect(document.querySelector(".chat-pane .crewlet-side-panel__body--flow")).not.toBeNull();
  });
});
