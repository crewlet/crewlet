/**
 * The chat screen's frame: who it is for, the Rooms panel, the top bar, the
 * keys, and what the screen holds above every room.
 *
 * The three shapes a reader can arrive in are not degrees of the same thing: a
 * reader without the Chatlet app, a credential acting as no seat, and a person.
 * The first is the frame's: the chat row names its app, so `app/App.test.tsx`
 * holds a room to the one refusal. The middle one is this screen's: an
 * ordinary state with a one-binding remedy, and the case this screen exists
 * to be clear about. The engine refuses every chat read to it, and if this
 * screen does not say what would change that, nothing does.
 */

import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { act as flush, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import { workspaceRow } from "~/app/nav.ts";
import { MAX_READER_MARKS } from "~/contract/chat.ts";
import { href, samePath } from "~/app/router.tsx";
import { currentReader, noteReader } from "~/lib/reader.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";
import { WRITE_REASONS } from "~/lib/useWriteAccess.ts";
import { QueryError, type ChatReadState, type QueryName } from "~/protocol/index.ts";
import {
  ADA,
  ADA_SESSION,
  actEngine,
  applied,
  mountChat,
  refusedForNow,
  unknown,
} from "~/test/chat.tsx";
import { fakeTransition } from "~/test/motion.ts";

import { packPosition, READ_FLUSH_MS, useReadCursors, type ReadCursors } from "./cursor.ts";
import { mountScreen } from "./frameKit.tsx";
import { resetDockForTest } from "./nav.tsx";
import { afterMicrotasks, runOutConfirmWaits, SENDS_UNCONFIRMED, settled } from "~/test/settle.ts";

const GENERAL = "0b0e9a8e-2f4c-4f7e-9d8a-5d1f0c6b7a10";
const LAUNCH = "6a3c1e2b-8d4f-4a9e-b7c6-1f2e3d4c5b6a";
const PLATFORM = "c1d2e3f4-a5b6-4c7d-8e9f-0a1b2c3d4e5f";
const WITH_BO = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d";

beforeEach(() => {
  localStorage.clear();
  resetDockForTest();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  sessionStorage.clear();
  localStorage.clear();
  location.hash = "#/";
});

const served = {
  read_level: "session",
  complete: true,
  position: { stream: "CREWLET_CHAT_LOG", generation: 1, seq: 12 },
};

/** One of the reader's rooms, as `chat_channels` answers it. */
function room(id: string, name: string, over: Record<string, unknown> = {}) {
  const { channel, ...rest } = over as { channel?: Record<string, unknown> };
  return {
    channel: {
      v: 1,
      id,
      kind: "public",
      name,
      created_at: "2026-01-01T00:00:00Z",
      ...channel,
    },
    revision: 3,
    unread: 0,
    last: {
      message_id: `${id}-last`,
      channel_seq: 4,
      at: "2026-01-01T00:04:00Z",
      position: { stream: "CREWLET_CHAT_LOG", generation: 1, seq: 40 },
    },
    ...rest,
  };
}

/** A row's test-only inputs: posts naming the reader, replies per thread, and
 *  whether the engine's count of the room stopped at its window. */
type Waits = { posts?: number; threads?: Record<string, number>; floor?: boolean };

/**
 * The reader's rooms, measured, with these rows, and what waits on them as the
 * engine counts it (`chatlet.Waiting`): a conversation's unread posts, a named
 * room's `posts`, each of its `threads`, nothing in a muted room.
 */
function rail(channels: unknown[], read: Partial<ChatReadState> = {}) {
  const waiting: { channel_id: string; root_id: string; count: number; capped: boolean }[] = [];
  const rows = (channels as (Record<string, unknown> & Waits)[]).map(
    ({ posts, threads, floor = false, ...row }) => {
      const { channel, unread, muted } = row as {
        channel: { id: string; kind: string };
        unread: number;
        muted?: boolean;
      };
      const direct = channel.kind === "dm" || channel.kind === "group";
      const own = direct ? unread : (posts ?? 0);
      if (!muted && own > 0)
        waiting.push({ channel_id: channel.id, root_id: "", count: own, capped: floor });
      for (const [root, count] of Object.entries(threads ?? {})) {
        if (!muted) waiting.push({ channel_id: channel.id, root_id: root, count, capped: floor });
      }
      return row;
    },
  );
  return {
    ...served,
    read_state: true,
    waiting,
    waiting_capped: false,
    read: { handle: "ada", revision: 1, cursors: {}, ...read },
    channels: rows,
  };
}

/** One room's detail, as `chat_channel` answers it. */
function detail(id: string, name: string, over: Record<string, unknown> = {}) {
  return {
    ...served,
    channel: { v: 1, id, kind: "public", name, created_at: "2026-01-01T00:00:00Z" },
    revision: 3,
    message_seq: 4,
    member: true,
    members: [
      { handle: "ada", joined_at: "2026-01-01T00:00:00Z" },
      { handle: "bo", joined_at: "2026-01-01T00:00:00Z" },
    ],
    ...over,
  };
}

/** A socket answering the rail, each room's detail and an empty transcript. */
function chatAnswers(channels: unknown[], read: Partial<ChatReadState> = {}) {
  return async (what: string, params?: Record<string, unknown>) => {
    const id = String(params?.channel_id ?? "");
    const row = (channels as { channel: { id: string; name: string; kind: string } }[]).find(
      (r) => r.channel.id === id,
    );
    switch (what) {
      case "chat_channels":
        return rail(channels, read);
      case "chat_channel":
        return detail(id, row?.channel.name ?? id, {
          channel: { ...row?.channel, v: 1, created_at: "2026-01-01T00:00:00Z" },
        });
      case "chat_messages":
        return { ...served, channel_id: id, messages: [] };
      // ACTIVITY IS WHERE THE BARE ADDRESS OPENS, so every suite mounted there
      // is asked for its feed: nothing has named the reader yet.
      case "chat_activity":
        return { ...served, items: [], unread: { mention: 0, reply: 0 }, read_state: true };
      default:
        // A QUESTION THIS SUITE DOES NOT ANSWER, as a node that serves no such
        // question answers it: never an empty object a view would read as an
        // answer of its shape.
        throw new QueryError("unknown_query");
    }
  };
}

/** A machine credential holding Chatlet, which the directory binds to no seat. */
const seatless = {
  ...ADA,
  login: "ci:deploy",
  owner: "ci:deploy",
  handle: "",
  name: "",
  kind: "",
  acts: [],
};

/** How many times a question was asked. */
const asks = (query: ReturnType<typeof vi.fn>, what: QueryName) =>
  query.mock.calls.filter(([asked]) => asked === what).length;

/** Press a key at the window, as the screen's keys hear it. */
function press(key: string, init: KeyboardEventInit = {}): void {
  flush(() => {
    window.dispatchEvent(
      new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init }),
    );
  });
}

/** Open the Rooms panel from Menu, and hand it back. */
async function openPanel(): Promise<HTMLElement> {
  fireEvent.click(await screen.findByRole("button", { name: /^Menu/ }));
  return screen.findByRole("dialog", { name: "Rooms" });
}

describe("who the screen is for", () => {
  test("a credential bound to no seat is told how a binding is made, not that chat is empty", async () => {
    // THE STRICTEST READ RULE IN THE TREE, and the one a person can actually
    // fix. Mutation: draw the remedy with no `to` and the last two lines fail.
    mountScreen({ viewer: seatless });
    await waitFor(() => expect(screen.getByText(/read as the seat you hold/i)).toBeTruthy());
    // THE SENTENCE'S OWN ELEMENT: a chip that takes its full stop is drawn with
    // it in one box, so the chip's parent is no longer the sentence.
    const said = screen.getByText(/bind this account to an open seat/).textContent ?? "";
    expect(said).toMatch(/To read and write here, bind this account to an open seat/);
    expect(said).toMatch(/crewlet iam bind <id> <seat>\. Its id/);
    expect(said).toMatch(/crewlet iam people -q ci:deploy/);
    expect(said).not.toMatch(/get work here/);
  });

  test("a credential bound to no seat is not asked for its rooms at all", async () => {
    const { socket } = mountScreen({ viewer: seatless });
    await waitFor(() => expect(screen.getByText(/read as the seat you hold/i)).toBeTruthy());
    expect(asks(socket.query, "chat_channels")).toBe(0);
  });

  // A REFUSAL THE ENGINE WROTE FOR THE READER IS DRAWN IN ITS OWN WORDS, where
  // the reader would otherwise see their rooms: never an empty list, and never
  // "in no rooms yet" over a list that could not be read.
  test("a refused rail says the engine's own sentence, not the generic one", async () => {
    const answers = chatAnswers([]);
    mountScreen({
      answer: async (what, params) => {
        if (what === "chat_channels") {
          throw new QueryError(
            "bad_params",
            null,
            "chat is read as a human seat: bind this credential with crewlet iam bind",
          );
        }
        return answers(what, params);
      },
    });
    const panel = await openPanel();
    await waitFor(() => expect(within(panel).getByText(/crewlet iam bind/)).toBeTruthy());
    expect(screen.queryByText(/the screen.s bug to fix/)).toBeNull();
    expect(screen.queryByText(/in no rooms yet/i)).toBeNull();
  });

  // A VIEWER READ THAT FAILED IS NO ANSWER, and holding the screen on it held
  // it for the minutes until the viewer's next poll. The rooms are asked, and
  // their own answer says what is true.
  test("a viewer read that failed still asks for the rooms, and draws them", async () => {
    const { socket } = mountScreen({
      viewer: new QueryError("timeout"),
      answer: chatAnswers([room(GENERAL, "general")]),
    });
    const panel = await openPanel();
    await waitFor(() => expect(within(panel).getByText("general")).toBeTruthy());
    expect(asks(socket.query, "chat_channels")).toBeGreaterThan(0);
    expect(screen.queryByText(/working out who you are/i)).toBeNull();
  });

  test("a reader in no rooms is told how a room comes to exist", async () => {
    mountScreen({ answer: chatAnswers([]) });
    await waitFor(() => expect(screen.getByText(/in no rooms yet/i)).toBeTruthy());
    expect(screen.getByText(/channel in the org chart/)).toBeTruthy();
  });

  // CHATLET OPENS ON ACTIVITY. The bare address is Activity said differently,
  // so it is drawn at once and the address is REPLACED: Back from Activity
  // leaves Chatlet rather than landing on a spelling the reader never chose.
  // Mutation: push instead of replace and the entry count goes red; draw
  // anything but Activity and the heading does.
  test("the bare address opens Activity, replacing the entry rather than pushing one", async () => {
    location.hash = "#/chatlet";
    const entries = history.length;
    mountScreen({ hash: "#/chatlet", answer: chatAnswers([]) });
    await waitFor(() => expect(location.hash).toBe("#/chatlet/activity"));
    expect(history.length).toBe(entries);
    expect(screen.getByRole("heading", { name: "Activity" })).toBeTruthy();
  });
});

describe("a reader view's head", () => {
  const VIEWS = [
    ["activity", "Activity"],
    ["threads", "Threads"],
    ["drafts", "Drafts and sent"],
    ["saved", "Saved"],
    ["new", "New message"],
    ["search", "Search chat"],
    ["browse", "Browse rooms"],
  ] as const;

  const topBar = () => screen.findByRole("navigation", { name: "Chatlet" });
  const trailHeading = () =>
    within(screen.getByRole("navigation", { name: "Breadcrumb" })).getByRole("heading", {
      level: 1,
    });

  // THE PAGE TRAIL NAMES THE VIEW, as the page's one h1, and neither the top
  // bar nor the view says it again. Mutation: draw a title in the bar.
  test.each(VIEWS)("%s is named once, by the page trail", async (path, title) => {
    mountScreen({ hash: `#/chatlet/${path}`, answer: chatAnswers([room(GENERAL, "general")]) });
    const bar = await topBar();
    await waitFor(() => expect(trailHeading().textContent).toBe(title));
    expect(screen.getAllByRole("heading", { level: 1 })).toEqual([trailHeading()]);
    expect(within(bar).queryByRole("heading")).toBeNull();
    expect(within(bar).queryByText(title, { exact: true })).toBeNull();
    const view = document.querySelector(".chat-view")!;
    expect(view.querySelector("h1")).toBeNull();
    expect(view.firstElementChild?.tagName).not.toBe("HEADER");
  });

  // LEAVING A VIEW TAKES ITS TOOLS WITH IT: the next view's replace them, and
  // a room's bar holds none.
  test("moving between views swaps the tools, and a room's bar holds none", async () => {
    mountScreen({ hash: "#/chatlet/activity", answer: chatAnswers([room(GENERAL, "general")]) });
    expect(await within(await topBar()).findByRole("button", { name: "Unread" })).toBeTruthy();

    flush(() => {
      location.hash = "#/chatlet/threads";
    });
    await waitFor(() => expect(trailHeading().textContent).toBe("Threads"));
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Unread" })).toBeNull();

    flush(() => {
      location.hash = `#/chatlet/${GENERAL}`;
    });
    await screen.findByLabelText(/^Message #general/);
    const bar = await topBar();
    expect(within(bar).queryByRole("heading")).toBeNull();
    expect(bar.querySelector(".chat-topbar-tools")?.childElementCount).toBe(0);
  });

  // A MOVE THAT TAKES FOCUS WITH THE VIEW IT LEAVES lands it on the page's
  // heading, not the page body. Mutation: drop the hand-off on a move.
  test("a move that removes the focused control focuses the trail's heading", async () => {
    mountScreen({ hash: "#/chatlet/activity", answer: chatAnswers([room(GENERAL, "general")]) });
    const unread = await within(await topBar()).findByRole("button", { name: "Unread" });
    flush(() => unread.focus());
    expect(document.activeElement).toBe(unread);

    flush(() => {
      location.hash = "#/chatlet/threads";
    });
    await waitFor(() => expect(trailHeading().textContent).toBe("Threads"));
    await waitFor(() => expect(document.activeElement).toBe(trailHeading()));
  });

  // FOCUS A CONTROL KEEPS is never taken: the hand-off is for focus the move
  // dropped. Mutation: focus the heading on every move.
  test("a move that leaves focus on a control that stays keeps it there", async () => {
    mountScreen({ hash: "#/chatlet/activity", answer: chatAnswers([room(GENERAL, "general")]) });
    const menu = await within(await topBar()).findByRole("button", { name: /^Menu/ });
    flush(() => menu.focus());

    flush(() => {
      location.hash = "#/chatlet/threads";
    });
    await waitFor(() => expect(trailHeading().textContent).toBe("Threads"));
    await afterMicrotasks();
    expect(document.activeElement).toBe(menu);
  });
});

describe("the Rooms panel", () => {
  const row = workspaceRow("chatlet");
  const views = (row?.sections ?? []).filter((s) => s.tab !== false && s.path.length > 1);

  // THE PANEL IS THE CHATLET ROW'S ONE SECTION RENDERER: `nav.ts` gives the
  // row no header strip, so a view the row declares as a tab and the panel
  // does not draw is a view nobody can reach from a room, and a name the panel
  // spells its own way is a view the trail and the palette call something else.
  test("draws every view the chat row declares, under the row's names, current by address", async () => {
    mountScreen({ hash: "#/chatlet/threads", answer: chatAnswers([room(GENERAL, "general")]) });
    const panel = await openPanel();
    // NOT VACUOUS: the row has views to hold.
    expect(views.length).toBeGreaterThanOrEqual(4);
    for (const section of views) {
      const link = within(panel).getByRole("link", { name: new RegExp(`^${section.label}`) });
      expect(link.getAttribute("href"), section.key).toBe(href(section.path));
      expect(link.getAttribute("aria-current"), section.key).toBe(
        samePath(section.path, ["chatlet", "threads"]) ? "page" : null,
      );
    }
  });

  test("lists the rooms under Starred, Rooms, Team rooms and Direct messages", async () => {
    mountScreen({
      answer: chatAnswers(
        [
          room(GENERAL, "general"),
          room(LAUNCH, "launch"),
          room(PLATFORM, "platform", { channel: { kind: "unit", unit: "platform" } }),
          room(WITH_BO, "", { channel: { kind: "dm", name: "" }, participants: ["ada", "bo"] }),
        ],
        { starred: [LAUNCH] },
      ),
    });
    const panel = await openPanel();
    const section = (name: string) => {
      const heading = within(panel).getByRole("button", { name: new RegExp(`^${name}`) });
      return heading.closest("[role='group'], section, div")?.parentElement ?? panel;
    };
    await waitFor(() => expect(within(panel).getByText("launch")).toBeTruthy());
    // A STARRED ROOM IS LISTED ONCE, under Starred, whatever its kind.
    expect(within(panel).getAllByText("launch")).toHaveLength(1);
    expect(within(section("Starred")).getByText("launch")).toBeTruthy();
    expect(within(section("Rooms")).getByText("general")).toBeTruthy();
    expect(within(section("Team rooms")).getByText("platform")).toBeTruthy();
    expect(within(section("Direct messages")).getByText("bo")).toBeTruthy();
  });

  test("badges what waits on the reader: a room's posts and its threads' replies, a floor where the engine stopped", async () => {
    // Each room is counted over its newest `chatlet.UnreadLimit` messages and
    // the answer SAYS when every one was unread, so "100+" renders a stated fact.
    mountScreen({
      answer: chatAnswers([
        room(WITH_BO, "", {
          channel: { kind: "dm", name: "" },
          participants: ["ada", "bo"],
          unread: 100,
          unread_capped: true,
          floor: true,
        }),
        room(LAUNCH, "launch", { unread: 9, posts: 4, threads: { "root-1": 3 } }),
      ]),
    });
    const panel = await openPanel();
    await waitFor(() => expect(within(panel).getByText("100+")).toBeTruthy());
    expect(within(panel).getByText("7")).toBeTruthy();
  });

  test("a direct conversation's every unread message waits on the reader", async () => {
    mountScreen({
      answer: chatAnswers([
        room(WITH_BO, "", {
          channel: { kind: "dm", name: "" },
          participants: ["ada", "bo"],
          unread: 3,
        }),
      ]),
    });
    const panel = await openPanel();
    await waitFor(() => expect(within(panel).getByText("3")).toBeTruthy());
  });

  test("a muted room is dimmed and badged with nothing, its messages still unread", async () => {
    // A MUTE SUPPRESSES NOTICE, never delivery: the badge is notice, so it
    // goes, and the row still says it is muted rather than looking caught up.
    mountScreen({
      answer: chatAnswers([room(GENERAL, "general", { unread: 3, posts: 2, muted: true })]),
    });
    const panel = await openPanel();
    // THE ROW SAYS IT IS MUTED, to a screen reader as to the eye.
    const row = await within(panel).findByRole("link", { name: /general.*muted/i });
    expect(row.textContent).not.toMatch(/2/);
  });

  test("a count with no read state behind it is not drawn as nothing unread", async () => {
    // The engine zeroes every count when the coordination record could not be
    // read and says so. Drawing that as a quiet panel is indistinguishable
    // from being caught up, so the panel says which one this is.
    const answers = chatAnswers([]);
    mountScreen({
      answer: async (what, params) =>
        what === "chat_channels"
          ? {
              ...served,
              read_state: false,
              waiting: [],
              waiting_capped: false,
              channels: [room(GENERAL, "general")],
            }
          : answers(what, params),
    });
    const panel = await openPanel();
    await waitFor(() => expect(within(panel).getByText(/couldn’t be read/i)).toBeTruthy());
  });

  test("a filter that matches nothing says so, and a match opens every section", async () => {
    mountScreen({ answer: chatAnswers([room(GENERAL, "general"), room(LAUNCH, "launch")]) });
    const panel = await openPanel();
    await waitFor(() => expect(within(panel).getByText("general")).toBeTruthy());
    const find = within(panel).getByRole("textbox", { name: "Find a room or person" });
    fireEvent.change(find, { target: { value: "laun" } });
    expect(within(panel).getByText("launch")).toBeTruthy();
    expect(within(panel).queryByText("general")).toBeNull();
    fireEvent.change(find, { target: { value: "nothing-like-it" } });
    expect(within(panel).getByText("No matches")).toBeTruthy();
  });

  test("picking a room closes the slid-in panel and opens the room", async () => {
    mountScreen({ answer: chatAnswers([room(GENERAL, "general"), room(LAUNCH, "launch")]) });
    const panel = await openPanel();
    fireEvent.click(await within(panel).findByRole("link", { name: /^launch/ }));
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/${LAUNCH}`));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Rooms" })).toBeNull());
  });

  // THE SLID-IN PANEL HAS ITS OWN WAY OUT. Below the shell's breakpoint it
  // covers the whole chat area, where there is no veil to press beside it.
  // And it fills its sheet, so its foot stays on the sheet's bottom edge.
  // Mutation: drop the Close control, or the sheet's `fill`, and this fails.
  test("the slid-in panel closes from its own Close control, and fills its sheet", async () => {
    mountScreen({ answer: chatAnswers([room(GENERAL, "general")]) });
    const panel = await openPanel();
    const place = location.hash;
    expect(panel.querySelector(".crewlet-modal__body--fill > .chat-rooms")).toBeTruthy();
    fireEvent.click(within(panel).getByRole("button", { name: "Close the panel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Rooms" })).toBeNull());
    // Closing is not a pick: the reader stays where they were.
    expect(location.hash).toBe(place);
  });

  // PINNED IS A PER-BROWSER CHOICE: the panel becomes a column beside the
  // conversation, the switchers it repeats leave the top bar, and a reload
  // keeps it. Mutation: drop the write to storage and the remount case fails.
  test("the pin docks the panel beside the conversation, and the browser keeps it", async () => {
    mountScreen({ answer: chatAnswers([room(GENERAL, "general")]) });
    const panel = await openPanel();
    fireEvent.click(within(panel).getByRole("button", { name: "Pin the panel" }));
    const dock = await screen.findByRole("navigation", { name: "Rooms" });
    // ONE LANDMARK NAMED ROOMS: the pinned column holds the panel's own
    // navigation and is no second landmark of that name.
    expect(screen.getAllByRole("navigation", { name: "Rooms" })).toHaveLength(1);
    expect(dock.closest(".chat-dock")).toBeTruthy();
    expect(screen.queryByRole("dialog", { name: "Rooms" })).toBeNull();
    // THE TOP BAR'S SWITCHERS leave it: the panel's own "Rooms" section stays.
    const bar = document.querySelector<HTMLElement>(".chat-topbar")!;
    expect(within(bar).queryByRole("button", { name: /^Rooms|Switch room/ })).toBeNull();
    expect(localStorage.getItem(STORAGE_KEYS.chatletRoomsDocked)).toBe("1");

    cleanup();
    mountScreen({ answer: chatAnswers([room(GENERAL, "general")]) });
    expect(await screen.findByRole("navigation", { name: "Rooms" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Unpin the panel" }));
    await waitFor(() => expect(localStorage.getItem(STORAGE_KEYS.chatletRoomsDocked)).toBe("0"));
  });

  // THE READER SIZES THE PINNED PANEL from its edge, by key as by pointer,
  // and the browser keeps the width. Mutation: drop the commit to storage and
  // the remount reads the screen's width again.
  test("the pinned panel is sized from its edge, and the browser keeps the width", async () => {
    localStorage.setItem(STORAGE_KEYS.chatletRoomsDocked, "1");
    mountScreen({ answer: chatAnswers([room(GENERAL, "general")]) });
    const handle = await screen.findByRole("separator", { name: "Resize the Rooms panel" });
    fireEvent.keyDown(handle, { key: "Enter" });
    fireEvent.keyDown(handle, { key: "ArrowRight" });
    await waitFor(() => expect(localStorage.getItem(STORAGE_KEYS.chatletRoomsWidth)).toBe("296"));
    const dock = document.querySelector<HTMLElement>(".chat-dock")!;
    expect(dock.style.getPropertyValue("--crewlet-dock-column-width")).toBe("296px");

    cleanup();
    mountScreen({ answer: chatAnswers([room(GENERAL, "general")]) });
    const again = await screen.findByRole("separator", { name: "Resize the Rooms panel" });
    expect(again.getAttribute("aria-valuenow")).toBe("296");
  });

  // UNPINNING EASES THE COLUMN SHUT rather than dropping it: the kit's dock
  // column keeps the panel drawn, inert, while its width eases to nothing
  // beside the conversation, and takes it away when that motion ends. Focus
  // that was in the panel goes to Menu, which brings the panel back, as the
  // panel starts to leave. jsdom runs no transitions, so the motion is the
  // column's own `getAnimations`, finished by the suite. Mutation: take the
  // panel away on the press and the first expectation goes red; hand the dock
  // no way back and the focus one does; ignore the motion and the last does.
  test("unpinning keeps the panel, inert, until its column has eased shut", async () => {
    // THE COLUMN'S OWN WIDTH TRANSITION: the kit waits on that motion and no
    // other.
    const motion = fakeTransition(".chat-dock", "width");
    try {
      localStorage.setItem(STORAGE_KEYS.chatletRoomsDocked, "1");
      mountScreen({ answer: chatAnswers([room(GENERAL, "general")]) });
      await screen.findByRole("navigation", { name: "Rooms" });
      const unpin = screen.getByRole("button", { name: "Unpin the panel" });
      unpin.focus();
      fireEvent.click(unpin);
      const leaving = document.querySelector(".chat-dock .crewlet-dock-column__panel");
      expect(leaving, "the panel is still drawn while its column eases shut").toBeTruthy();
      expect(leaving?.hasAttribute("inert")).toBe(true);
      expect(document.activeElement, "focus goes to Menu, which brings it back").toBe(
        screen.getByRole("button", { name: /^Menu/ }),
      );
      await flush(async () => motion.finish());
      await waitFor(() =>
        expect(
          document.querySelector(".chat-dock .crewlet-dock-column__panel"),
          "gone once it has closed",
        ).toBeNull(),
      );
      expect(
        document.querySelector(".chat-dock"),
        "the column stays, as wide as nothing",
      ).toBeTruthy();
    } finally {
      motion.restore();
    }
  });
});

// A PANE NEVER LIES OVER PART OF A LIVE ROOM. Where a pinned panel, a pane
// and the transcript's floor do not fit side by side, the panel gives way while
// the pane is open and comes back when it closes; the pane stands beside the
// conversation. Mutation: drop `crowded` from the dock's rule and the panel
// stays pinned beside the pane.
describe("a pinned panel beside an open pane", () => {
  function measured(width: number) {
    const real = HTMLElement.prototype.getBoundingClientRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement,
    ) {
      if (!this.classList.contains("chat-app")) return real.call(this);
      return {
        x: 0,
        y: 0,
        top: 0,
        left: 0,
        bottom: 800,
        right: width,
        width,
        height: 800,
      } as DOMRect;
    });
    vi.stubGlobal("innerWidth", width);
  }

  afterEach(() => vi.restoreAllMocks());

  test.each([
    [
      "gives way where the three would crowd the transcript",
      850,
      `?pane=details:${GENERAL}:about`,
      false,
    ],
    ["stays where all three fit", 1000, `?pane=details:${GENERAL}:about`, true],
    ["stays with no pane open", 850, "", true],
  ])("%s", async (_, width, query, docked) => {
    measured(width);
    localStorage.setItem(STORAGE_KEYS.chatletRoomsDocked, "1");
    mountScreen({
      hash: `#/chatlet/${GENERAL}${query}`,
      answer: chatAnswers([room(GENERAL, "general")]),
    });
    await screen.findByRole("button", { name: /^Menu/ });
    await waitFor(() =>
      expect(!!document.querySelector(".chat-app.is-docked"), "docked").toBe(docked),
    );
  });
});

describe("the top bar", () => {
  test("names the open room on the Rooms switcher, and Direct messages on the other", async () => {
    mountScreen({ hash: `#/chatlet/${GENERAL}`, answer: chatAnswers([room(GENERAL, "general")]) });
    expect(await screen.findByRole("button", { name: /#general/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: /Direct messages/ })).toBeTruthy();
  });

  test("Menu carries the sidebar's figure of what waits on the reader", async () => {
    mountScreen({
      answer: chatAnswers([
        room(GENERAL, "general", { unread: 5, posts: 2 }),
        room(WITH_BO, "", {
          channel: { kind: "dm", name: "" },
          participants: ["ada", "bo"],
          unread: 3,
        }),
      ]),
    });
    expect(await screen.findByRole("button", { name: "Menu, 5 waiting for you" })).toBeTruthy();
  });

  // CATCH UP LEADS THE ROOM'S MORE MENU, and only the room's: Ask Crewlet is
  // the page bar's own button. With nothing unread it summarizes the room.
  test("More leads with Catch up while something is unread, and opens it as the room's pane", async () => {
    mountScreen({
      hash: `#/chatlet/${GENERAL}`,
      answer: chatAnswers([room(GENERAL, "general", { unread: 4 })]),
      // A READER WHO MAY ASK: where they may not, the entry is held (`CatchUp.test.tsx`).
      assistant: {
        open: false,
        unavailable: null,
        toggle: () => undefined,
        ask: () => undefined,
        askAbout: () => undefined,
      },
    });
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    const items = await screen.findAllByRole("menuitem");
    expect(items[0]?.textContent).toMatch(/Catch up with Ask Crewlet/);
    fireEvent.click(items[0]!);
    await waitFor(() =>
      expect(new URLSearchParams(location.hash.split("?")[1]).get("pane")).toBe(
        `catchup:${GENERAL}`,
      ),
    );
  });

  test("More summarizes a room read through", async () => {
    mountScreen({ hash: `#/chatlet/${GENERAL}`, answer: chatAnswers([room(GENERAL, "general")]) });
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    const items = await screen.findAllByRole("menuitem");
    expect(items[0]?.textContent).toMatch(/Summarize with Ask Crewlet/);
  });

  test("the members chip counts the room and opens its members", async () => {
    mountScreen({ hash: `#/chatlet/${GENERAL}`, answer: chatAnswers([room(GENERAL, "general")]) });
    fireEvent.click(await screen.findByRole("button", { name: "2 members" }));
    await waitFor(() =>
      expect(new URLSearchParams(location.hash.split("?")[1]).get("pane")).toBe(
        `details:${GENERAL}:members`,
      ),
    );
  });

  // A STAR PAST THE ENGINE'S CAP IS REFUSED rather than dropping an older one,
  // so the menu says so before the press. Mutation: drop the cap check and the
  // item is pressable with nothing said.
  test("Add to Starred is held, with why, once the reader keeps the engine's cap of stars", async () => {
    const full = Array.from({ length: MAX_READER_MARKS }, (_, i) => `starred-${i}`);
    mountScreen({
      hash: `#/chatlet/${GENERAL}`,
      answer: chatAnswers([room(GENERAL, "general")], { starred: full }),
    });
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    const star = await screen.findByRole("menuitem", { name: /Add to Starred/ });
    expect(star.getAttribute("aria-disabled")).toBe("true");
    expect(star.textContent).toMatch(new RegExp(`starred ${MAX_READER_MARKS} rooms`));
  });

  // A UNIT'S ROOM IS THE ORG CHART'S: no leave is offered, since the next
  // apply would put the reader back. A public room offers one.
  test("Leave is offered on a public room, and never on a team's room", async () => {
    mountScreen({ hash: `#/chatlet/${GENERAL}`, answer: chatAnswers([room(GENERAL, "general")]) });
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    expect(await screen.findByRole("menuitem", { name: /Leave #general/ })).toBeTruthy();
    cleanup();
    mountScreen({
      hash: `#/chatlet/${PLATFORM}`,
      answer: chatAnswers([
        room(PLATFORM, "platform", { channel: { kind: "unit", unit: "platform" } }),
      ]),
    });
    fireEvent.click(await screen.findByRole("button", { name: "More" }));
    await screen.findByRole("menuitem", { name: /Room details/ });
    expect(screen.queryByRole("menuitem", { name: /Leave/ })).toBeNull();
  });
});

// THE SWITCHER'S COUNT IS THE OTHER ROOMS', drawn beside the open room's
// name, so its name says so rather than reading as the open room's own.
// Mutation: drop the Count's label and the name reads "#general 2".
test("a switcher's count says it is what waits in the other rooms", async () => {
  mountScreen({
    hash: `#/chatlet/${GENERAL}`,
    answer: chatAnswers([
      room(GENERAL, "general"),
      room(LAUNCH, "launch", { unread: 2, posts: 2 }),
    ]),
  });
  const trigger = await screen.findByRole("button", { name: /#general/ });
  await waitFor(() => expect(trigger.textContent).toContain("2 waiting in other rooms"));
  expect(trigger.getAttribute("title")).toBe("Switch room. 2 waiting in other rooms");
});

describe("the keys", () => {
  const three = [
    room(GENERAL, "general"),
    room(LAUNCH, "launch", { unread: 2 }),
    room(PLATFORM, "platform"),
  ];

  test("Alt with an arrow moves between rooms, and with Shift between rooms with unread messages", async () => {
    mountScreen({ hash: `#/chatlet/${GENERAL}`, answer: chatAnswers(three) });
    await screen.findByRole("button", { name: /#general/ });
    press("ArrowDown", { altKey: true });
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/${LAUNCH}`));
    press("ArrowDown", { altKey: true });
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/${PLATFORM}`));
    // Only LAUNCH is unread, so from PLATFORM the step lands there.
    press("ArrowDown", { altKey: true, shiftKey: true });
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/${LAUNCH}`));
    // AND THE BARE ARROW IS NOBODY'S KEY HERE.
    press("ArrowDown");
    await afterMicrotasks();
    expect(location.hash).toBe(`#/chatlet/${LAUNCH}`);
  });

  // THE NEXT ROOM IS THE ROW BELOW, in the Rooms panel's sections, never the
  // next in the store's own order (newest activity first). Here the store
  // lists a conversation, a room and a starred room; the panel lists Starred,
  // then Rooms, then Direct messages. Mutation: step through `frame.channels`
  // again and the first press lands on the conversation.
  test("Alt with an arrow follows the panel's sections, not the store's order", async () => {
    const DM = "d1e2f3a4-b5c6-4d7e-8f9a-0b1c2d3e4f5a";
    const store = [
      room(DM, "", { channel: { kind: "dm" }, participants: ["founder", "ada"] }),
      room(GENERAL, "general"),
      room(LAUNCH, "launch"),
    ];
    mountScreen({ hash: `#/chatlet/${LAUNCH}`, answer: chatAnswers(store, { starred: [LAUNCH] }) });
    await screen.findByRole("button", { name: /#launch/ });
    press("ArrowDown", { altKey: true });
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/${GENERAL}`));
    press("ArrowDown", { altKey: true });
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/${DM}`));
    press("ArrowUp", { altKey: true });
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/${GENERAL}`));
  });

  // AT ONCE, never on the cursor's interval (READ_FLUSH_MS): the press is
  // looked for once the work the key started has settled, on no clock.
  test("Escape marks the open room read through its newest message, written at once", async () => {
    const presses = actEngine((tool) => applied(tool));
    const { socket } = mountScreen({
      hash: `#/chatlet/${GENERAL}`,
      answer: chatAnswers([room(GENERAL, "general", { unread: 4 })]),
    });
    await screen.findByRole("button", { name: /#general/ });
    // THE ROOM'S NEWEST MESSAGE IS READ FIRST, which the mark is written through.
    await settled(() => socket.query.mock.calls.length);
    press("Escape");
    await settled(() => presses.length);
    expect(presses.filter((p) => p.tool === "mark_chat_read").map((p) => p.args)).toContainEqual({
      cursors: { [GENERAL]: expect.any(Number) },
    });
  });

  test("Escape with a pane open closes nothing of the room's read state", async () => {
    // A PANE LISTENS FOR ESCAPE ITSELF, and closing it is just closing it.
    const presses = actEngine((tool) => applied(tool));
    mountScreen({
      hash: `#/chatlet/${GENERAL}?pane=details:${GENERAL}:about`,
      answer: chatAnswers([room(GENERAL, "general", { unread: 4 })]),
    });
    await screen.findByRole("button", { name: /#general/ });
    press("Escape");
    await settled(() => presses.length);
    expect(presses.filter((p) => p.tool === "mark_chat_read")).toEqual([]);
  });

  // EVERY RULE THE FRAME WRITES FOR THE PANE REACHES THE PANE AS THIS SCREEN
  // DRAWS IT. The pane is drawn inside a host that draws no box, so a rule
  // written for it as the grid's child matched nothing, and under the fold a
  // pane took a row of its own beneath the conversation. Each rule is checked
  // with the grid in the state the rule names (`has-pane`, `is-narrow`).
  // Mutation: write one of them as `.chat-app.has-pane > .chat-pane` and this
  // goes red.
  test("every frame rule for the pane matches the pane the screen draws", async () => {
    mountScreen({
      hash: `#/chatlet/${GENERAL}?pane=details:${GENERAL}:about`,
      answer: chatAnswers([room(GENERAL, "general")]),
    });
    await screen.findByRole("button", { name: /#general/ });
    const pane = await waitFor(() => {
      const found = document.querySelector<HTMLElement>(".chat-pane");
      expect(found).not.toBeNull();
      return found!;
    });
    const app = pane.closest<HTMLElement>(".chat-app")!;
    const sheet = readFileSync(
      join(dirname(fileURLToPath(import.meta.url)), "../../styles/chatlet-frame.css"),
      "utf8",
    ).replace(/\/\*[\s\S]*?\*\//g, "");
    const selectors = [...sheet.matchAll(/([^{}@;]+)\{/g)]
      .flatMap((m) => m[1]!.split(","))
      .map((sel) => sel.trim())
      .filter((sel) => /\.chat-pane(?![\w-])/.test(sel) && /\.chat-app\b/.test(sel));
    expect(selectors.length, "the frame's rules for the pane").toBeGreaterThanOrEqual(2);
    for (const selector of selectors) {
      const states = [
        ...(selector.match(/\.chat-app((?:\.[\w-]+)*)/)?.[1] ?? "").matchAll(/\.([\w-]+)/g),
      ]
        .map((m) => m[1]!)
        .filter((name) => !app.classList.contains(name));
      app.classList.add(...states);
      try {
        expect(pane.matches(selector), selector).toBe(true);
      } finally {
        app.classList.remove(...states);
      }
    }
  });

  // A PANE BESIDE THE CONVERSATION IS AS WIDE AS ITS TRACK. The kit's panel
  // rests at its own width (420px), wider than the frame's pane track (400px,
  // 340px on a snug screen), and the area's clip cut its end edge: Close,
  // Following, the messages' ends and Send. Read through the cascade of the
  // kit's panel rule and the frame's own rules for a wide screen. Mutation:
  // drop the frame's `width: auto` and the panel keeps its resting width.
  test("a pane beside the conversation takes its track's width, not the panel's own", async () => {
    mountScreen({
      hash: `#/chatlet/${GENERAL}?pane=details:${GENERAL}:about`,
      answer: chatAnswers([room(GENERAL, "general")]),
    });
    await screen.findByRole("button", { name: /#general/ });
    const pane = await waitFor(() => {
      const found = document.querySelector<HTMLElement>(".chat-pane.crewlet-side-panel");
      expect(found).not.toBeNull();
      return found!;
    });
    const kit = readFileSync(
      join(
        dirname(fileURLToPath(import.meta.url)),
        "../../../node_modules/@crewlethq/ui/dist/styles.css",
      ),
      "utf8",
    );
    const panelRule = kit.match(/\.crewlet-side-panel\s*\{[^}]*\}/)?.[0] ?? "";
    expect(panelRule, "the kit's panel rule").toMatch(/width:/);
    const frame = withoutContainerRules(
      readFileSync(
        join(dirname(fileURLToPath(import.meta.url)), "../../styles/chatlet-frame.css"),
        "utf8",
      ).replace(/\/\*[\s\S]*?\*\//g, ""),
    );
    const style = document.createElement("style");
    style.textContent = `${panelRule}\n${frame}`;
    document.head.append(style);
    try {
      expect(pane.closest(".chat-app")!.classList.contains("has-pane")).toBe(true);
      expect(getComputedStyle(pane).width).toBe("auto");
    } finally {
      style.remove();
    }
  });

  test("the command key with F searches the open room", async () => {
    mountScreen({ hash: `#/chatlet/${GENERAL}`, answer: chatAnswers([room(GENERAL, "general")]) });
    await screen.findByRole("button", { name: /#general/ });
    press("f", { ctrlKey: true });
    await waitFor(() => expect(location.hash).toBe(`#/chatlet/search?in=${GENERAL}`));
  });
});

// A DIRECT MESSAGE ASKED FOR BY ADDRESS (`#/chatlet?dm=<handle>`), which is the
// seat page's and the seat peek's door: it is New message with that seat
// chosen, and the address is replaced so a reload or Back does not ask again.
test("a direct message asked for by address is New message, with the address replaced", async () => {
  mountScreen({ hash: "#/chatlet?dm=bo", answer: chatAnswers([]) });
  await waitFor(() => expect(location.hash).toBe("#/chatlet/new?to=bo"));
});

// THE OUTBOX OUTLIVES THE ROOM. A room is remounted for every room opened, and
// an outbox kept inside it threw the unanswered rows away with it, an
// `unknown` row's Retry under its own operation key included, which is the only
// safe move for that message: typed again, it is said twice.
test("an unanswered message and its same-id retry survive a look at another room", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  const presses = actEngine((tool) => (tool === "post_message" ? unknown(tool) : applied(tool)));
  const posts = () => presses.filter((p) => p.tool === "post_message").length;
  mountScreen({
    hash: `#/chatlet/${GENERAL}`,
    answer: chatAnswers([room(GENERAL, "general"), room(LAUNCH, "launch")]),
  });
  const box = (await screen.findByLabelText(/^Message #general/)) as HTMLTextAreaElement;
  fireEvent.change(box, { target: { value: "did that land?" } });
  const send = screen.getByRole("button", { name: /^send$/i });
  await waitFor(() => expect(send.getAttribute("aria-disabled")).not.toBe("true"));
  fireEvent.click(send);
  await runOutConfirmWaits(posts, SENDS_UNCONFIRMED);
  await screen.findByRole("button", { name: /send again/i });

  flush(() => {
    location.hash = `#/chatlet/${LAUNCH}`;
  });
  await screen.findByLabelText(/^Message #launch/);
  // NOT DRAWN IN A ROOM IT WAS NOT SAID IN.
  expect(screen.queryByText("did that land?")).toBeNull();

  flush(() => {
    location.hash = `#/chatlet/${GENERAL}`;
  });
  await screen.findByLabelText(/^Message #general/);
  expect(await screen.findByText("did that land?")).toBeTruthy();
  const retry = await screen.findByRole("button", { name: /send again/i });
  await waitFor(() => expect(retry.getAttribute("aria-disabled")).not.toBe("true"));
  fireEvent.click(retry);
  await runOutConfirmWaits(posts, 2 * SENDS_UNCONFIRMED);
  const [first, ...again] = presses.filter((p) => p.tool === "post_message");
  expect(new Set(again.map((p) => p.opId))).toEqual(new Set([first!.opId]));
});

/** The arguments of each read-state write among `presses`, in order. */
const marks = (presses: { tool: string; args: unknown }[]) =>
  presses.filter(({ tool }) => tool === "mark_chat_read").map(({ args }) => args);

// THE PLACE IN A ROOM IS WHERE THE READER PUTS IT, by hand as much as by
// reading, and what the seat's record loses of it is written again: a room of
// two messages, read on screen as it opens.
describe("a room's place", () => {
  const said = (seq: number) => ({
    message: {
      v: 1,
      id: `m-${seq}`,
      channel_id: GENERAL,
      author: "bo",
      author_kind: "agent",
      body: `line ${seq}`,
      created_at: "2026-01-01T00:00:00Z",
    },
    channel_seq: seq,
    position: { stream: "CREWLET_CHAT_LOG", generation: 1, seq },
  });
  const twelve = packPosition(said(12).position)!;

  /**
   * The open room, with the menu of the newest message in it to press in.
   * `record` is the read state the rooms' answer carries and `log` how far it
   * says the chat log goes; `answer` is what the engine answers a press with.
   */
  async function openRoom(
    record: ChatReadState = { handle: "ada", revision: 40 },
    answer?: Parameters<typeof actEngine>[0],
  ) {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const presses = actEngine(answer);
    const answers = chatAnswers(
      [
        room(GENERAL, "general", {
          unread: 1,
          last: { message_id: "m-12", channel_seq: 12, position: said(12).position },
        }),
      ],
      record,
    );
    const log = { ...served.position };
    const { store } = mountScreen({
      hash: `#/chatlet/${GENERAL}`,
      answer: async (what, params) =>
        what === "chat_messages"
          ? { ...served, channel_id: GENERAL, messages: [said(12), said(11)] }
          : { ...(await answers(what, params)), position: { ...log } },
    });
    const row = (await screen.findByText("line 12")).closest<HTMLElement>("[data-message-id]")!;
    const markUnread = async () => {
      fireEvent.click(within(row).getByRole("button", { name: "More actions" }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "Mark unread" }));
    };
    const interval = () =>
      flush(async () => {
        await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
      });
    return { presses, row, markUnread, interval, record, log, store };
  }

  // Mutation: leave the cursor writer out of the press, and the reading that
  // waited for the interval marks the room read again.
  test("Mark unread is not undone by what the reader read before it", async () => {
    const { presses, markUnread, interval } = await openRoom();
    await markUnread();
    await interval();
    await interval();
    expect(marks(presses)).toEqual([{ rewind: { [GENERAL]: twelve - 1 } }]);
  });

  // A PRESS THAT DID NOT MOVE THE PLACE leaves it where reading put it.
  // Mutation: leave the writer holding the room back, and what had been read
  // there is never written.
  test("is written as read after all where the engine refuses Mark unread", async () => {
    const refusals = [refusedForNow("mark_chat_read", "this node is draining")];
    const { presses, markUnread, interval } = await openRoom(
      undefined,
      (tool) => refusals.shift() ?? applied(tool),
    );
    await markUnread();
    await interval();
    await interval();
    expect(marks(presses)).toEqual([
      { rewind: { [GENERAL]: twelve - 1 } },
      { cursors: { [GENERAL]: twelve } },
    ]);
  });

  test("is written as read after all where Mark unread was pressed offline and never sent", async () => {
    const { presses, markUnread, interval, store } = await openRoom();
    flush(() => store.setConnected(false));
    await markUnread();
    flush(() => store.setConnected(true));
    await interval();
    await interval();
    expect(marks(presses)).toEqual([{ cursors: { [GENERAL]: twelve } }]);
  });

  // IT MAY HAVE LANDED, and a "Mark unread" undone is not seen. Mutation: let
  // the writer go on whatever the press came to.
  test("stays unread where nobody can say whether Mark unread landed", async () => {
    const { presses, markUnread, interval } = await openRoom(undefined, unknown);
    await markUnread();
    await runOutConfirmWaits(() => marks(presses).length, SENDS_UNCONFIRMED);
    await interval();
    await interval();
    expect(marks(presses)).toEqual(
      Array.from({ length: SENDS_UNCONFIRMED }, () => ({ rewind: { [GENERAL]: twelve - 1 } })),
    );
  });

  // WHY A MARK WAS NOT TAKEN IS SAID, since it was pressed in a message's tray
  // or menu, which draw no refusal. Mutation: say nothing of what it came to.
  test.each([
    ["refused", "this node is draining"],
    ["pressed offline", WRITE_REASONS.offline],
  ])("a mark on a message that was %s says why", async (how, why) => {
    const { row, markUnread, store } = await openRoom(undefined, (tool) =>
      refusedForNow(tool, why),
    );
    if (how === "pressed offline") flush(() => store.setConnected(false));
    await markUnread();
    fireEvent.click(within(row).getByRole("button", { name: "Save for later" }));
    for (const title of ["Not marked unread", "Not saved for later"]) {
      const [toast] = await screen.findAllByText(title);
      expect(toast!.parentElement!.textContent).toBe(title + why);
    }
  });

  // Mutation: have the press only `see` the room, which this tab had read as
  // far already, and it says "Marked as read" and writes nothing.
  test("a room marked unread is marked read again by a press, which writes it at once", async () => {
    const { presses, markUnread } = await openRoom();
    await markUnread();
    await waitFor(() => expect(marks(presses)).toHaveLength(1));
    press("Escape");
    await waitFor(() => expect(screen.getByText("Marked as read")).toBeTruthy());
    await afterMicrotasks();
    expect(marks(presses)).toEqual([
      { rewind: { [GENERAL]: twelve - 1 } },
      { cursors: { [GENERAL]: twelve } },
    ]);
  });

  // A BROKER PUT BACK FROM AN OLDER COPY of its store: the state it sends takes
  // the place of the tab's, which asks for the rooms again, and their answer
  // holds what the copy knew: here no record of this seat, so no revision
  // either. Mutation: tell the writer of no state.
  test("is written again where the record comes back older and without it", async () => {
    const { presses, interval, record, store } = await openRoom();
    await interval();
    expect(marks(presses)).toEqual([{ cursors: { [GENERAL]: twelve } }]);
    record.revision = undefined;
    flush(() => store.applyChatRead({ handle: "ada", replaces: true }));
    await interval();
    await interval();
    expect(marks(presses)).toEqual([
      { cursors: { [GENERAL]: twelve } },
      { cursors: { [GENERAL]: twelve } },
    ]);
  });

  // THE CHAT LOG CAN HAVE BEEN PUT BACK WITH IT, which the answer that carries
  // the older record says and the one drawn until then does not. Mutation: take
  // the log's end from whichever answer the rooms gave last.
  test("is not written again past where the chat log was put back to", async () => {
    const { presses, interval, record, log, store } = await openRoom();
    await interval();
    record.revision = 7;
    log.seq = 5;
    flush(() => store.applyChatRead({ handle: "ada", revision: 7, replaces: true }));
    await interval();
    await interval();
    expect(marks(presses)).toEqual([{ cursors: { [GENERAL]: twelve } }]);
  });

  // WHAT THE LAST FLUSH WROTE IS THE RECORD'S from the flush's own answer on:
  // the rooms may not have been answered since, and a store that went back to
  // what they last said has lost it all the same. Mutation: tell the writer of
  // the rooms' answers alone.
  test("is written again where the store lost it before the rooms were answered since", async () => {
    const five = packPosition(said(5).position)!;
    const before = { handle: "ada", revision: 40, cursors: { [GENERAL]: five } };
    const after = { handle: "ada", revision: 41, cursors: { [GENERAL]: twelve } };
    const { presses, interval, store } = await openRoom({ ...before }, (tool) =>
      applied(tool, { read: after }),
    );
    await interval();
    expect(marks(presses)).toEqual([{ cursors: { [GENERAL]: twelve } }]);
    // AN ANSWER THE FLUSH OVERTOOK is no store gone back: the rooms are asked
    // again as the record moves, and answer with it as it was before. Mutation:
    // tell the writer of each of the rooms' answers as well as of the flush's.
    await interval();
    await interval();
    expect(marks(presses)).toHaveLength(1);
    flush(() => store.applyChatRead({ ...before, replaces: true }));
    await interval();
    await interval();
    expect(marks(presses)).toEqual([
      { cursors: { [GENERAL]: twelve } },
      { cursors: { [GENERAL]: twelve } },
    ]);
  });

  // WHAT THE TAB HOLDS IS THE LAST SEAT'S for a moment where its seat has moved:
  // how far they had read says nothing about this one. Mutation: follow the
  // state the tab holds, whoever it names.
  test("is not taken for put back by what another seat had read there", async () => {
    const record: ChatReadState = {
      handle: "bo",
      revision: 30,
      cursors: { [GENERAL]: twelve + 100 },
    };
    const { presses, interval, store } = await openRoom(record);
    Object.assign(record, { handle: "ada", revision: 40, cursors: { [GENERAL]: 5 } });
    flush(() => store.applyChatRead({ handle: "ada", revision: 40, replaces: false }));
    await interval();
    expect(marks(presses)).toEqual([{ cursors: { [GENERAL]: twelve } }]);
  });
});

// A TAB HANDED TO ANOTHER READER, OR READING AS ANOTHER SEAT, WRITES NOTHING
// OF THE LAST ONE. A different person signing in hands the whole tab over by
// a reload (`lib/session.ts`): its storage emptied and the new reader noted
// first, then the page goes, which fires the `pagehide` the cursor writer
// flushes on. A seat that moves under the same person remounts the screen,
// whose cleanup flushes too. Either flush, sent, would write the last one's
// reading as the next one's.
describe("a tab handed to another reader, or a seat that moves", () => {
  /** The tab's cursor writer, as the screen's own hook holds it, for `seat`. */
  function Reader({
    seat,
    onReader,
  }: {
    seat: { current: string };
    onReader: (cursors: ReadCursors) => void;
  }) {
    onReader(useReadCursors(seat));
    return null;
  }

  async function mountReader(strict = false) {
    const reader = ADA_SESSION.person;
    vi.useFakeTimers();
    noteReader(reader);
    const presses = actEngine();
    const seat = { current: "ada" };
    let cursors: ReadCursors | null = null;
    mountChat(<Reader seat={seat} onReader={(held) => (cursors = held)} />, { strict });
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    return { presses, seat, current: () => cursors! };
  }

  test("a hand-over writes nothing of the last reader, not even on the way out", async () => {
    const { presses, current } = await mountReader();
    current().see("room-1", 900);
    sessionStorage.clear();
    noteReader("person-bo");
    flush(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(READ_FLUSH_MS * 2);
    });
    expect(currentReader()).toBe("person-bo");
    expect(marks(presses)).toEqual([]);
  });

  test("the same reader keeps what they read, and it is written", async () => {
    const { presses, current } = await mountReader();
    current().see("room-1", 900);
    noteReader(ADA_SESSION.person);
    flush(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(marks(presses)).toEqual([{ cursors: { "room-1": 900 } }]);
  });

  test("a tab that learns its reader after the writer was made still writes", async () => {
    vi.useFakeTimers();
    const presses = actEngine();
    const seat = { current: "ada" };
    let cursors: ReadCursors | null = null;
    mountChat(<Reader seat={seat} onReader={(held) => (cursors = held)} />);
    expect(currentReader()).toBeNull();
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(currentReader()).toBe(ADA_SESSION.person);
    cursors!.see("room-1", 900);
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(READ_FLUSH_MS * 2);
    });
    expect(marks(presses)).toEqual([{ cursors: { "room-1": 900 } }]);
  });

  test("a seat that moved under the writer drops its reading rather than write it", async () => {
    const { presses, seat, current } = await mountReader();
    current().see("room-1", 900);
    seat.current = "ada-2";
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(READ_FLUSH_MS * 2);
    });
    expect(marks(presses)).toEqual([]);
    seat.current = "ada";
    current().see("room-1", 950);
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(READ_FLUSH_MS * 2);
    });
    expect(marks(presses)).toEqual([]);
  });

  // A READ CURSOR THE NODE REFUSED FOR NOW IS WRITTEN AGAIN WHEN IT SAID: the
  // refusal's `Retry-After` reaches the writer, which put it back for the
  // fifteen-second interval whatever it named. Mutation: drop the wait from
  // the writer's put-back and the second write lands at the interval.
  test("a read cursor refused for now is written again on the engine's wait", async () => {
    const reader = ADA_SESSION.person;
    vi.useFakeTimers();
    noteReader(reader);
    let refuse = true;
    const presses = actEngine((tool) =>
      tool === "mark_chat_read" && refuse
        ? refusedForNow(tool, "This node is draining.", 30)
        : applied(tool),
    );
    let cursors: ReadCursors | null = null;
    mountChat(<Reader seat={{ current: "ada" }} onReader={(held) => (cursors = held)} />);
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    cursors!.see("room-1", 900);
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    });
    expect(marks(presses)).toHaveLength(1);
    refuse = false;
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(30_000 - 1);
    });
    expect(marks(presses)).toHaveLength(1);
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(marks(presses)).toEqual([
      { cursors: { "room-1": 900 } },
      { cursors: { "room-1": 900 } },
    ]);
  });

  test("under StrictMode the writer set up again still takes what is read", async () => {
    const { presses, current } = await mountReader(true);
    current().see("room-1", 700);
    await flush(async () => {
      await vi.advanceTimersByTimeAsync(READ_FLUSH_MS);
    });
    expect(marks(presses)).toEqual([{ cursors: { "room-1": 700 } }]);
  });

  test("a seat that moves remounts the screen: its unsent message and draft go", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const presses = actEngine((tool) => (tool === "post_message" ? unknown(tool) : applied(tool)));
    // THE VIEWER THE SOCKET ANSWERS, moved in place below.
    const viewer: Record<string, unknown> = { ...ADA };
    const { store } = mountScreen({
      hash: `#/chatlet/${GENERAL}`,
      viewer,
      answer: chatAnswers([room(GENERAL, "general")]),
    });
    const box = (await screen.findByLabelText(/^Message #general/)) as HTMLTextAreaElement;
    fireEvent.change(box, { target: { value: "said as ada" } });
    const send = screen.getByRole("button", { name: /^send$/i });
    await waitFor(() => expect(send.getAttribute("aria-disabled")).not.toBe("true"));
    fireEvent.click(send);
    await runOutConfirmWaits(
      () => presses.filter((p) => p.tool === "post_message").length,
      SENDS_UNCONFIRMED,
    );
    await screen.findByRole("button", { name: /send again/i });
    fireEvent.change(box, { target: { value: "half a thought of ada's" } });

    // THE DIRECTORY BINDS THE PERSON ELSEWHERE: the engine closes the socket,
    // and the reconnect asks the viewer again.
    Object.assign(viewer, { owner: "ada-2", handle: "ada-2" });
    flush(() => store.setConnected(false));
    flush(() => store.setConnected(true));
    await waitFor(() => expect(screen.queryByText("said as ada")).toBeNull());
    expect(screen.queryByRole("button", { name: /send again/i })).toBeNull();
    const fresh = (await screen.findByLabelText(/^Message #general/)) as HTMLTextAreaElement;
    expect(fresh.value).toBe("");
  });
});

/** A stylesheet with its `@container` blocks taken out: the rules for a wide screen. */
function withoutContainerRules(css: string): string {
  let out = "";
  let at = 0;
  for (let start = css.indexOf("@container"); start >= 0; start = css.indexOf("@container", at)) {
    out += css.slice(at, start);
    let depth = 0;
    let i = css.indexOf("{", start);
    for (; i < css.length; i++) {
      if (css[i] === "{") depth++;
      else if (css[i] === "}" && --depth === 0) break;
    }
    at = i + 1;
  }
  return out + css.slice(at);
}
