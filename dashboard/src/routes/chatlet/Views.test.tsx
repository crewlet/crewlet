/**
 * The reader's views: Activity, Threads, Saved, Drafts and sent, New message.
 *
 * THE INVARIANTS: each view is the engine's answer about the reader, asked by
 * its own name; a row read in Activity is marked read through its room's
 * cursor; Unfollow and Remove write the reader's own marks and are drawn for
 * every reader, held with why (`app/writeGate.test.tsx` names this suite for
 * `Views.tsx`); a new message opens its conversation only when there is
 * something to say, and lands the reader in it.
 */

import type { ReactNode } from "react";
import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { ADA, actEngine, applied, type Pressed } from "~/test/chat.tsx";
import { LIVE_REFETCH_MS } from "~/lib/chatLive.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { MAX_DIRECT_PARTICIPANTS } from "~/contract/chat.ts";
import { CHAT_ORG, SERVED, WRITE_READERS, heldWith } from "~/test/chatAccess.ts";

import { mountView } from "./frameKit.tsx";
import {
  ActivityView,
  DraftsView,
  EMPTY_ACTIVITY,
  NewMessageView,
  SavedView,
  ThreadsView,
} from "./Views.tsx";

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

const RAIL = { ...SERVED, read_state: true, waiting: [], waiting_capped: false, channels: [] };

let presses: Pressed[];

beforeEach(() => {
  presses = actEngine((tool) =>
    applied(tool, tool === "open_dm" ? { channel: "dm-1", kind: "dm" } : {}),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

function mount(
  children: ReactNode,
  hash: string,
  answers: Record<string, unknown>,
  viewer: Record<string, unknown> = ADA,
) {
  const mounted = mountView(children, {
    hash,
    viewer,
    answers: { chat_channels: RAIL, ...answers } as never,
  });
  act(() => mounted.store.applyOrg(CHAT_ORG as never));
  return mounted;
}

describe("Activity", () => {
  const item = {
    key: "mention:m-2",
    kind: "mention",
    message_id: "m-2",
    channel_id: ROOM,
    channel_name: "launch",
    channel_kind: "public",
    actor: "bo",
    actor_kind: "human",
    excerpt: "@ada can you look?",
    at: "2026-10-30T09:00:00Z",
    unread: true,
    read_through: 41,
  };
  const FEED = { ...SERVED, items: [item], unread: { mention: 1, reply: 0 }, read_state: true };

  const asked = (socket: { query: { mock: { calls: unknown[][] } } }, what: string) =>
    socket.query.mock.calls.some(([name]) => name === what);
  const MESSAGE = { ...SERVED, channel_kind: "public", view: view("m-2", "bo") };

  // NOTHING OPEN ON ARRIVAL: the list is the whole view, and each item reads
  // as the message it is, in full, with why it is here under it.
  test("arrives with nothing open: the list is the whole view and each item reads in full", async () => {
    const { socket } = mount(<ActivityView />, "#/chatlet/activity", {
      chat_activity: FEED,
      chat_message: MESSAGE,
    });
    const row = await screen.findByRole("button", { name: /Mention in #launch/ });
    expect(within(row).getByText(/can you look\?/)).toBeTruthy();
    expect(document.querySelector(".crewlet-list-detail--alone")).not.toBeNull();
    expect(document.querySelector(".crewlet-list-detail__detail")).toBeNull();
    expect(row.querySelector(".crewlet-inbox-row__text--lines-all")).not.toBeNull();
    expect(row.getAttribute("aria-current")).toBeNull();
    // A DAY HEADS ITS ITEMS.
    expect(screen.getByRole("heading", { name: /2026|day|Thursday|Today|Yesterday/ })).toBeTruthy();
    // Nothing is read in place until something is opened.
    expect(asked(socket, "chat_message")).toBe(false);
    // A row is an item of a list, never an item of the navigation itself.
    expect(row.closest("li")?.parentElement?.tagName).toBe("UL");
  });

  test("opening an item splits the view beside it, clamps the list, marks it read and keeps it in the address", async () => {
    const { socket } = mount(<ActivityView />, "#/chatlet/activity", {
      chat_activity: FEED,
      chat_message: MESSAGE,
    });
    fireEvent.click(await screen.findByRole("button", { name: /Mention in #launch/ }));
    await waitFor(() => expect(location.hash).toContain("item=mention%3Am-2"));
    await waitFor(() =>
      expect(document.querySelector(".crewlet-list-detail__detail")).not.toBeNull(),
    );
    expect(document.querySelector(".crewlet-list-detail--half")).not.toBeNull();
    expect(document.querySelector(".crewlet-list-detail--alone")).toBeNull();
    const row = screen.getByRole("button", { name: /Mention in #launch/ });
    expect(row.getAttribute("aria-current")).toBe("true");
    expect(row.querySelector(".crewlet-inbox-row__text--lines-2")).not.toBeNull();
    await waitFor(() => expect(asked(socket, "chat_message")).toBe(true));
    const pane = document.querySelector<HTMLElement>(".chat-detail-pane")!;
    expect(within(pane).getByRole("button", { name: "Open in room" })).toBeTruthy();
    await waitFor(() => expect(presses).toHaveLength(1));
    expect(presses[0]).toMatchObject({ tool: "mark_chat_read", args: { cursors: { [ROOM]: 41 } } });
  });

  // A REPLY IS READ IN ITS THREAD: its own place moves, never the room's, which
  // would read every other thread's replies below it too. Mutation: send the
  // room's cursor for every row and the press names the room.
  test("opening an unread reply marks it read through its thread's place alone", async () => {
    const reply = {
      ...item,
      key: "reply:r-2",
      kind: "reply",
      message_id: "r-2",
      thread_root: "m-1",
      excerpt: "merged",
    };
    mount(<ActivityView />, "#/chatlet/activity", {
      chat_activity: { ...FEED, items: [reply], unread: { mention: 0, reply: 1 } },
      chat_message: { ...MESSAGE, view: view("r-2", "bo", { thread_root: "m-1" }) },
    });
    fireEvent.click(await screen.findByRole("button", { name: /Reply in #launch/ }));
    await waitFor(() => expect(presses).toHaveLength(1));
    expect(presses[0]).toMatchObject({
      tool: "mark_chat_read",
      args: { thread_cursors: { "m-1": 41 } },
    });
    expect(presses[0]!.args).not.toHaveProperty("cursors");
  });

  test("an address with an item opens it, as a reload does", async () => {
    mount(<ActivityView />, "#/chatlet/activity?item=mention%3Am-2", {
      chat_activity: FEED,
      chat_message: MESSAGE,
    });
    const row = await screen.findByRole("button", { name: /Mention in #launch/ });
    await waitFor(() => expect(row.getAttribute("aria-current")).toBe("true"));
    expect(document.querySelector(".crewlet-list-detail__detail")).not.toBeNull();
  });

  test("Escape and Close give the list the whole view back, with focus on the row", async () => {
    mount(<ActivityView />, "#/chatlet/activity?item=mention%3Am-2", {
      chat_activity: FEED,
      chat_message: MESSAGE,
    });
    const row = await screen.findByRole("button", { name: /Mention in #launch/ });
    await waitFor(() =>
      expect(document.querySelector(".crewlet-list-detail__detail")).not.toBeNull(),
    );
    row.focus();
    fireEvent.keyDown(row, { key: "Escape" });
    await waitFor(() => expect(location.hash).not.toContain("item="));
    await waitFor(() => expect(document.querySelector(".crewlet-list-detail__detail")).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(
        screen.getByRole("button", { name: /Mention in #launch/ }),
      ),
    );

    fireEvent.click(screen.getByRole("button", { name: /Mention in #launch/ }));
    const back = await screen.findByRole("button", { name: "Back to Activity" });
    fireEvent.click(back);
    await waitFor(() => expect(document.querySelector(".crewlet-list-detail__detail")).toBeNull());
  });

  test("an item in a thread opens the thread pane a room uses", async () => {
    const { socket } = mount(<ActivityView />, "#/chatlet/activity", {
      chat_activity: {
        ...FEED,
        items: [{ ...item, key: "t:m-3", kind: "reply", message_id: "m-3", thread_root: "m-1" }],
      },
      chat_thread: { ...SERVED, root: view("m-1", "ada"), replies: [view("m-3", "bo")] },
    });
    fireEvent.click(await screen.findByRole("button", { name: /Reply in #launch thread/ }));
    expect(await screen.findByRole("heading", { name: "Thread" })).toBeTruthy();
    await waitFor(() => expect(asked(socket, "chat_thread")).toBe(true));
    expect(asked(socket, "chat_message")).toBe(false);
  });

  // A CONVERSATION OF THE READER AND THE ACTOR ALONE IS NOT NAMED: its title
  // is the actor's own name, which the row has just said. A group
  // conversation and a named room still are.
  test("the context line names the room, except a conversation of the reader and the actor alone", async () => {
    const summary = (id: string, kind: string, participants: string[]) => ({
      channel: { v: 1, id, kind, created_at: "2026-10-01T00:00:00Z" },
      participants,
      unread: 0,
    });
    const row = (key: string, kind: string, channel: string, channelKind: string) => ({
      ...item,
      key,
      kind,
      emoji: ":+1:",
      message_id: key,
      channel_id: channel,
      channel_kind: channelKind,
      channel_name: channelKind === "public" ? "launch" : undefined,
      unread: false,
    });
    mount(<ActivityView />, "#/chatlet/activity", {
      chat_channels: {
        ...RAIL,
        channels: [
          summary("dm-1", "dm", ["ada", "bo"]),
          summary("grp-1", "group", ["ada", "bo", "ops"]),
        ],
      },
      chat_activity: {
        ...FEED,
        items: [
          row("reply-dm", "reply", "dm-1", "dm"),
          row("mention-dm", "mention", "dm-1", "dm"),
          row("reaction-dm", "reaction", "dm-1", "dm"),
          row("reply-group", "reply", "grp-1", "group"),
          row("reply-room", "reply", ROOM, "public"),
        ],
      },
    });
    const contexts = async () =>
      (await screen.findAllByText(/^(Reply|Mention|Reaction) in /)).map((el) => el.textContent);
    await waitFor(async () => expect(await contexts()).toHaveLength(5));
    expect(await contexts()).toEqual([
      "Reply in a direct message",
      "Mention in a direct message",
      "Reaction in a direct message",
      "Reply in Bo Chen, Ops Agent",
      "Reply in #launch",
    ]);
  });

  // A FRAME ANYWHERE MOVES THE FEED, and a move never gives up the read out:
  // the frames that come while its first page is out are answered by one read
  // after it, and that read lands. Given up at every window, a company that
  // kept talking faster than one read's round trip left the feed as it was.
  // The clock is faked, so every window is the case's own.
  // Mutation: re-read the first page through the pager's refresh, which asks
  // it through `refetch`, and every window gives the read out up for another.
  test("a burst of frames while the first page is out costs one read after it, and the page lands", async () => {
    const held: (() => void)[] = [];
    let hold = false;
    let feed = { ...FEED, items: [] as (typeof item)[] };
    const { socket, store } = mount(<ActivityView />, "#/chatlet/activity", {
      chat_activity: feed,
    });
    const reads = () =>
      socket.query.mock.calls.filter(
        ([what, params]) => what === "chat_activity" && (params as { limit?: number }).limit !== 1,
      ).length;
    socket.query.mockImplementation(async (what: string, params?: Record<string, unknown>) => {
      if (what === "viewer") return structuredClone(ADA);
      if (what === "chat_channels") return RAIL;
      if (what !== "chat_activity" || params?.limit === 1 || !hold) return feed;
      const answer = feed;
      return new Promise((resolve) => held.push(() => resolve(answer)));
    });
    await screen.findByText(EMPTY_ACTIVITY.all.title);
    const before = reads();
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    try {
      hold = true;
      feed = FEED;
      const frame = (seq: number) =>
        act(() =>
          store.applyChatChange({
            channel_id: ROOM,
            op: "post",
            op_id: `op-${seq}`,
            message_id: `m-${seq}`,
            channel_seq: seq,
            at: "2026-10-30T09:00:00Z",
            position: { stream: "CREWLET_CHAT_LOG", generation: 1, seq },
          } as never),
        );
      frame(1);
      for (let seq = 2; seq <= 6; seq++) {
        await act(() => vi.advanceTimersByTimeAsync(LIVE_REFETCH_MS - 50));
        frame(seq);
      }
      await act(() => vi.advanceTimersByTimeAsync(LIVE_REFETCH_MS));
      expect(reads() - before, "the first frame's read, still out through the burst").toBe(1);
      hold = false;
      await act(async () => held.shift()?.());
      await afterMicrotasks();
      expect(
        screen.getByRole("button", { name: /Mention in #launch/ }),
        "the read out lands",
      ).toBeTruthy();
      expect(reads() - before, "and one read after it, for the frames it was sent before").toBe(2);
    } finally {
      vi.useRealTimers();
    }
  });

  test("the Unread filter asks the engine for the unread rows", async () => {
    const { socket } = mount(<ActivityView />, "#/chatlet/activity", {
      chat_activity: FEED,
      chat_message: { ...SERVED, channel_kind: "public", view: view("m-2", "bo") },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Unread" }));
    await waitFor(() =>
      expect(
        socket.query.mock.calls.some(
          ([what, params]) => what === "chat_activity" && (params as { unread?: boolean })?.unread,
        ),
      ).toBe(true),
    );
  });
});

// EACH OF ACTIVITY'S TABS SAYS WHAT IT GATHERS when it holds nothing: Mentions
// and Reactions once repeated All's sentence about replies and reactions.
test("Activity's empty tabs each say what they gather, never All's sentence", () => {
  const lines = Object.values(EMPTY_ACTIVITY).map((empty) => empty.description);
  expect(new Set(lines).size).toBe(lines.length);
  expect(EMPTY_ACTIVITY.mention.description).toMatch(/names you/);
  expect(EMPTY_ACTIVITY.reply.description).toMatch(/thread you follow/);
  expect(EMPTY_ACTIVITY.reaction.description).toMatch(/reaction/i);
  for (const tab of ["mention", "reply", "reaction"] as const) {
    expect(EMPTY_ACTIVITY[tab].description).not.toBe(EMPTY_ACTIVITY.all.description);
  }
});

describe("Threads", () => {
  const THREADS = {
    ...SERVED,
    read_state: true,
    threads: [
      {
        channel_id: ROOM,
        channel_name: "launch",
        channel_kind: "public",
        reason: "replied",
        root: view("m-1", "bo"),
        latest: [view("m-2", "ops", { thread_root: "m-1" })],
      },
    ],
  };

  // THE SIDEBAR'S COUNT FOR EACH THREAD, off the frame's one reading: a thread
  // with replies waiting says how many, one with none says nothing.
  test("each thread says how many of its replies wait on the reader", async () => {
    mount(<ThreadsView />, "#/chatlet/threads", {
      chat_threads: THREADS,
      chat_channels: {
        ...RAIL,
        waiting: [{ channel_id: ROOM, root_id: "m-1", count: 2, capped: false }],
      },
    });
    expect(await screen.findByText("2 waiting on you")).toBeTruthy();
  });

  test("a thread with nothing waiting carries no count", async () => {
    mount(<ThreadsView />, "#/chatlet/threads", { chat_threads: THREADS });
    await screen.findByRole("button", { name: /^unfollow$/i });
    expect(screen.queryByText(/waiting on you/)).toBeNull();
  });

  test("Unfollow writes the reader's own mark", async () => {
    mount(<ThreadsView />, "#/chatlet/threads", { chat_threads: THREADS });
    fireEvent.click(await screen.findByRole("button", { name: /^unfollow$/i }));
    await waitFor(() => expect(presses).toHaveLength(1));
    expect(presses[0]).toMatchObject({
      tool: "mark_chat_read",
      args: { unfollow: [{ channel_id: ROOM, root_id: "m-1" }] },
    });
  });

  // THE LAST CARD'S PRESS HANDS FOCUS TO THE PAGE'S HEADING, the trail's last
  // crumb, outside the view. Mutation: look a title up in the top bar.
  test("Unfollow on the last thread hands focus to the page trail's heading", async () => {
    mount(<ThreadsView />, "#/chatlet/threads", { chat_threads: THREADS });
    const unfollow = await screen.findByRole("button", { name: /^unfollow$/i });
    act(() => unfollow.focus());
    fireEvent.click(unfollow);
    const trail = screen.getByRole("navigation", { name: "Breadcrumb" });
    const heading = within(trail).getByRole("heading", { level: 1, name: "Threads" });
    await waitFor(() => expect(document.activeElement).toBe(heading));
    expect(screen.getAllByRole("heading", { level: 1 })).toEqual([heading]);
  });

  test.each(WRITE_READERS)("Unfollow is drawn for $who, held with why", async (reader) => {
    mount(<ThreadsView />, "#/chatlet/threads", { chat_threads: THREADS }, reader.viewer);
    await heldWith(await screen.findByRole("button", { name: /^unfollow$/i }), reader.reason);
  });
});

describe("Saved", () => {
  const SAVED = {
    ...SERVED,
    read_state: true,
    saved: [
      {
        mark: { channel_id: ROOM, message_id: "m-1", at: "2026-10-30T09:00:00Z" },
        channel_name: "launch",
        channel_kind: "public",
        view: view("m-1", "bo"),
      },
      {
        mark: { channel_id: ROOM, message_id: "m-9", at: "2026-10-29T09:00:00Z" },
        channel_name: "launch",
        channel_kind: "public",
        gone: true,
      },
    ],
  };

  test("a message that is gone says so, and can still be removed", async () => {
    mount(<SavedView />, "#/chatlet/saved", { chat_saved: SAVED });
    expect(await screen.findByText(/isn’t there any more/)).toBeTruthy();
    const removes = screen.getAllByRole("button", { name: /^remove$/i });
    fireEvent.click(removes[1]!);
    await waitFor(() => expect(presses).toHaveLength(1));
    expect(presses[0]).toMatchObject({
      tool: "mark_chat_read",
      args: { unsave: [{ channel_id: ROOM, message_id: "m-9" }] },
    });
  });

  // Mutation: hand focus to a title in the top bar.
  test("Remove on the last saved message hands focus to the page trail's heading", async () => {
    mount(<SavedView />, "#/chatlet/saved", { chat_saved: { ...SAVED, saved: [SAVED.saved[0]] } });
    const remove = await screen.findByRole("button", { name: /^remove$/i });
    act(() => remove.focus());
    fireEvent.click(remove);
    const trail = screen.getByRole("navigation", { name: "Breadcrumb" });
    const heading = within(trail).getByRole("heading", { level: 1, name: "Saved" });
    await waitFor(() => expect(document.activeElement).toBe(heading));
  });

  test.each(WRITE_READERS)("Remove is drawn for $who, held with why", async (reader) => {
    mount(<SavedView />, "#/chatlet/saved", { chat_saved: SAVED }, reader.viewer);
    const [first] = await screen.findAllByRole("button", { name: /^remove$/i });
    await heldWith(first!, reader.reason);
  });
});

describe("Drafts and sent", () => {
  test("nothing waiting says what lands here", async () => {
    mount(<DraftsView />, "#/chatlet/drafts", { chat_sent: { ...SERVED, messages: [] } });
    expect(await screen.findByText("Nothing waiting")).toBeTruthy();
  });

  test("is titled as the Rooms panel and the breadcrumb name it", async () => {
    mount(<DraftsView />, "#/chatlet/drafts", { chat_sent: { ...SERVED, messages: [] } });
    expect(await screen.findByRole("heading", { level: 1, name: "Drafts and sent" })).toBeTruthy();
  });

  // ONE NAME: the view is "Drafts and sent", so its tabs are Drafts and Sent;
  // the first read "Drafts and unsent". And its empty line is a person's
  // sentence, with no "engine" in it.
  test("its tabs are Drafts and Sent, and the empty line names no engine", async () => {
    mount(<DraftsView />, "#/chatlet/drafts", { chat_sent: { ...SERVED, messages: [] } });
    const tabs = await screen.findAllByRole("tab");
    expect(tabs.map((tab) => tab.textContent?.replace(/\d+$/, "").trim())).toEqual([
      "Drafts",
      "Sent",
    ]);
    const empty = (await screen.findByText("Nothing waiting")).parentElement!;
    expect(empty.textContent).not.toMatch(/engine/i);
  });

  test("Sent lists what the reader said, newest first, from the engine", async () => {
    const { socket } = mount(<DraftsView />, "#/chatlet/drafts", {
      chat_sent: {
        ...SERVED,
        messages: [{ channel_name: "launch", channel_kind: "public", view: view("m-5", "ada") }],
      },
    });
    fireEvent.click(await screen.findByRole("tab", { name: /^sent/i }));
    expect(await screen.findByText("said m-5")).toBeTruthy();
    expect(socket.query.mock.calls.some(([what]) => what === "chat_sent")).toBe(true);
  });

  // THE READER IS THE AUTHOR OF EVERY SENT CARD, so a card is headed by where
  // the message went. Mutation: head it by the room's title again and this
  // goes red with "Bo Chen", the other person's name, as its head.
  test("Sent heads each message by where it went: to whom, or in which room", async () => {
    const dm = {
      ...view("m-6", "ada"),
      message: { ...view("m-6", "ada").message, channel_id: "dm-1" },
    };
    mount(<DraftsView />, "#/chatlet/drafts", {
      chat_channels: {
        ...RAIL,
        channels: [
          {
            channel: { v: 1, id: "dm-1", kind: "dm", created_at: "2026-10-01T00:00:00Z" },
            participants: ["ada", "bo"],
            unread: 0,
          },
        ],
      },
      chat_sent: {
        ...SERVED,
        messages: [
          { channel_kind: "dm", view: dm },
          { channel_name: "launch", channel_kind: "public", view: view("m-5", "ada") },
        ],
      },
    });
    fireEvent.click(await screen.findByRole("tab", { name: /^sent/i }));
    expect(await screen.findByText("To Bo Chen")).toBeTruthy();
    expect(screen.getByText("In #launch")).toBeTruthy();
    expect(screen.queryByText("Bo Chen")).toBeNull();
  });
});

describe("New message", () => {
  test("opens the conversation only to say something, then lands in it", async () => {
    mount(<NewMessageView />, "#/chatlet/new?to=bo", {});
    const to = await screen.findByRole("textbox", { name: /who the message is to/i });
    expect(within(to.closest("div")!.parentElement!).getByText("Bo Chen")).toBeTruthy();
    expect(screen.getByText(/starts a new conversation with Bo Chen/)).toBeTruthy();
    expect(presses).toHaveLength(0);
    const box = screen.getByRole("textbox", { name: /^message$/i });
    fireEvent.change(box, { target: { value: "hello" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(presses.map((p) => p.tool)).toEqual(["open_dm", "post_message"]));
    expect(presses[0]!.args).toEqual({ to: ["bo"] });
    expect(presses[1]!.args).toMatchObject({ channel: "dm-1", body: "hello" });
    await waitFor(() => expect(location.hash).toContain("/chatlet/dm-1"));
  });

  test("holds a conversation to the engine's direct limit, the reader included", async () => {
    // EIGHT OTHERS ARE NINE PEOPLE, one past `MAX_DIRECT_PARTICIPANTS`: the
    // engine would refuse the conversation, so the message is held with why
    // and nobody more is offered.
    const crowd = Array.from({ length: MAX_DIRECT_PARTICIPANTS }, (_, n) => `p${n}`);
    mount(<NewMessageView />, `#/chatlet/new?to=${crowd.join(",")}`, {});
    expect(await screen.findByText(/That’s 9 people counting you/, { selector: "p" })).toBeTruthy();
    fireEvent.change(screen.getByRole("textbox", { name: /^message$/i }), {
      target: { value: "hello" },
    });
    await heldWith(
      screen.getByRole("button", { name: /^send$/i }),
      `That’s 9 people counting you, and a conversation holds at most ${MAX_DIRECT_PARTICIPANTS}. For more, start a room.`,
    );
    fireEvent.change(screen.getByRole("textbox", { name: /who the message is to/i }), {
      target: { value: "b" },
    });
    expect(screen.queryByText("Bo Chen")).toBeNull();
    expect(presses).toHaveLength(0);
  });
});
