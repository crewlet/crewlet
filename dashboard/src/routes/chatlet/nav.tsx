/**
 * The one way every part of the Chatlet screen moves a reader, and what the
 * screen holds above every place.
 *
 * Where a reader is, a place and the pane over it, is an address, which
 * `places.ts` spells and reads back; the navigation here only moves between
 * addresses ([ChatNav]).
 *
 * # What the screen holds above every place
 *
 * The frame (`Chat.tsx`) holds what outlives a place: the reader's rooms (the
 * rail), the outbox, the read cursor writer, and the open room's own detail.
 * They are handed down through [useChatFrame] and [useOpenRoom] rather than
 * read again below, because a second read of one answer is a second answer
 * that can disagree with the first, and the socket runs four questions at a
 * time.
 */

import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import { useNavigator } from "~/app/router.tsx";
import { STORAGE_KEYS } from "~/lib/storage.ts";
import type { ChatWaiting } from "~/lib/chatRooms.ts";
import type { QueryResult } from "~/lib/useQuery.ts";
import type {
  ChatChannel,
  ChatChannelDetail,
  ChatChannelSummary,
  ChatChannelsAnswer,
  ChatMessageView,
  LogPosition,
} from "~/protocol/index.ts";

import type { ReadCursors } from "./cursor.ts";
import type { OutboxHandle } from "./outbox.ts";
import type { ReaderCounts } from "./panelViews.ts";
import {
  paneAfter,
  placeHref,
  placePath,
  placeQuery,
  type ChatPane,
  type ChatPlace,
} from "./places.ts";
import type { RoomListOptions } from "./rooms.ts";

// ---------------------------------------------------------------------------
// The navigation every part of the screen moves through
// ---------------------------------------------------------------------------

/**
 * A gesture in progress: finished or abandoned, never a place, so never an
 * address (`#/chatlet/new-room` would be a page nobody can be on).
 */
export type ChatDialog =
  | { kind: "new-room" }
  | { kind: "shortcuts" }
  | { kind: "delete" | "erase"; channelID: string; message: ChatMessageView }
  | { kind: "archive"; room: string; archive: boolean }
  | { kind: "people" | "topic" | "description" | "template" | "retention" | "prune"; room: string };

/** The Rooms panel: slid in over the conversation, or docked beside it. */
export interface RoomsPanel {
  /** The sheet is slid in. Never true while docked. */
  open: boolean;
  /** The panel is a column beside the conversation. Never true when narrow,
   *  nor while an open pane leaves no room for it. */
  docked: boolean;
  /** Menu: docked, shows and hides the column; otherwise slides the sheet. */
  toggle: () => void;
  close: () => void;
  /** Pin (true) or unpin (false), remembered for this browser. */
  dock: (docked: boolean) => void;
}

export interface ChatNav {
  place: ChatPlace;
  pane: ChatPane | null;
  /**
   * A new place, keeping only the pane [paneAfter] keeps. Pushes; with
   * `replace`, replaces the entry instead, for a place said differently
   * rather than a place gone to (a search refined as it is typed, whose
   * every prefix would otherwise be a step of Back).
   */
  go: (place: ChatPlace, opts?: { replace?: boolean | undefined }) => void;
  /** A room, optionally landing on one of its messages. */
  openRoom: (id: string, opts?: { message?: string | undefined }) => void;
  /**
   * The flashed message has been landed on: drop it from the address (by
   * replace), so the same link flashes again when it is followed again.
   */
  landed: () => void;
  /**
   * A thread. From a room it opens in that room; from a view (Threads,
   * Activity, Saved) it opens beside the view, which stays where it was.
   */
  openThread: (room: string, root: string) => void;
  openPane: (pane: ChatPane) => void;
  closePane: () => void;
  /** An anchor's href, so a link is a real link (middle click, copy). */
  hrefOf: (place: ChatPlace, pane?: ChatPane | null) => string;
  dialog: ChatDialog | null;
  openDialog: (dialog: ChatDialog) => void;
  closeDialog: () => void;
  /**
   * The chat area is narrower than `app/layout.ts`'s `CHAT_NARROW`: the Rooms
   * panel is never pinned, and a pane covers the conversation.
   */
  narrow: boolean;
  rooms: RoomsPanel;
}

const ChatNavContext = createContext<ChatNav | null>(null);

/** The screen's navigation. Throws outside it: that is a wiring bug. */
export function useChatNav(): ChatNav {
  const nav = useContext(ChatNavContext);
  if (!nav) throw new Error("useChatNav outside the Chatlet screen");
  return nav;
}

export const ChatNavProvider = ChatNavContext.Provider;

/**
 * Whether the Rooms panel is docked, as this browser remembers it.
 *
 * A PER-BROWSER CONVENIENCE, as a dragged panel width is (`lib/storage.ts`):
 * how somebody likes their screen laid out, which no other reader and no
 * other device needs to agree on. Read and written through one subscription,
 * so a second tab's pin is not this tab's business until it reloads, and a
 * refused accessor (a private window) reads as unpinned.
 */
const dockListeners = new Set<() => void>();

function readDocked(): boolean {
  try {
    return localStorage.getItem(STORAGE_KEYS.chatletRoomsDocked) === "1";
  } catch {
    return false;
  }
}

function writeDocked(docked: boolean): void {
  try {
    localStorage.setItem(STORAGE_KEYS.chatletRoomsDocked, docked ? "1" : "0");
  } catch {
    // Refused storage: the choice lasts until the tab reloads.
    memoryDocked = docked;
  }
  for (const listener of dockListeners) listener();
}

/** What a tab whose storage refuses every write remembers instead. */
let memoryDocked: boolean | null = null;

function docked(): boolean {
  return memoryDocked ?? readDocked();
}

function subscribeDocked(listener: () => void): () => void {
  dockListeners.add(listener);
  return () => dockListeners.delete(listener);
}

/** Forget a pin a suite made. Imported by tests only. */
export function resetDockForTest(): void {
  memoryDocked = null;
}

/**
 * Build the screen's navigation for the place the address names.
 *
 * Held by the frame (`Chat.tsx`) and handed down through [ChatNavProvider]:
 * one value per render, so every control that reads it agrees on where the
 * reader is. `narrow` and `crowded` are the frame's measurement of the chat
 * area's own width, never the window's: the app sidebar, a peek and the
 * assistant's column take shares of the window no media query can see.
 * `crowded`: a pane is open where a pinned panel beside it would leave the
 * transcript under its floor, so the panel slides in from Menu meanwhile.
 */
export function useChatNavigation(
  place: ChatPlace,
  pane: ChatPane | null,
  { narrow, crowded }: { narrow: boolean; crowded: boolean },
): ChatNav {
  const router = useNavigator();
  const pinned = useSyncExternalStore(subscribeDocked, docked, () => false);
  const [sheet, setSheet] = useState(false);
  const [dialog, setDialog] = useState<ChatDialog | null>(null);

  const move = useCallback(
    (next: ChatPlace, nextPane: ChatPane | null, replace = false) =>
      (replace ? router.replace : router.to)(placePath(next), placeQuery(next, nextPane)),
    [router],
  );

  const go = useCallback(
    (next: ChatPlace, opts?: { replace?: boolean | undefined }) =>
      move(next, paneAfter(pane, next), opts?.replace === true),
    [move, pane],
  );

  const isDocked = pinned && !narrow && !crowded;
  const rooms = useMemo<RoomsPanel>(
    () => ({
      open: sheet && !isDocked,
      docked: isDocked,
      toggle: () => (isDocked ? writeDocked(false) : setSheet((open) => !open)),
      close: () => setSheet(false),
      dock: (next) => {
        setSheet(false);
        writeDocked(next);
      },
    }),
    [sheet, isDocked],
  );

  return useMemo<ChatNav>(
    () => ({
      place,
      pane,
      go,
      openRoom: (id, opts) => go({ kind: "room", id, message: opts?.message }),
      landed: () => {
        if (place.kind !== "room" || !place.message) return;
        const here: ChatPlace = { kind: "room", id: place.id };
        router.replace(placePath(here), placeQuery(here, pane));
      },
      openThread: (room, root) => {
        const next: ChatPlace = place.kind === "room" ? { kind: "room", id: room } : place;
        move(next, { kind: "thread", room, root });
      },
      openPane: (next) => move(place, next),
      closePane: () => move(place, null),
      hrefOf: (target, targetPane = null) => placeHref(target, targetPane),
      dialog,
      openDialog: setDialog,
      closeDialog: () => setDialog(null),
      narrow,
      rooms,
    }),
    [place, pane, go, move, router, dialog, narrow, rooms],
  );
}

// ---------------------------------------------------------------------------
// What the frame holds for every place
// ---------------------------------------------------------------------------

/** What the screen holds above every place, for the places to read. */
export interface ChatFrame {
  /** The seat this tab reads as. */
  viewer: string;
  /** A handle to the chart's name for it, or the handle itself. */
  nameOf: (handle: string) => string;
  /** The reader's own rooms, newest activity first (`chat_channels`). */
  rail: QueryResult<ChatChannelsAnswer>;
  channels: readonly ChatChannelSummary[];
  /** The badges are a measurement (`rooms.ts`'s `badgesAreMeasured`). */
  measured: boolean;
  /** What waits on the reader, room by room (`lib/chatRooms.ts`); null unmeasured. */
  waiting: ChatWaiting | null;
  /** Every message still being sent, from every room (`outbox.ts`). */
  outbox: OutboxHandle;
  /** The seat's one read cursor writer (`cursor.ts`). */
  cursors: ReadCursors;
  /**
   * Mark a room read through `through`, or through its newest message as the
   * rail last saw it, and write it now rather than at the next flush: the
   * reader asked for it, and a badge that stays after the press reads as a
   * press that did nothing.
   */
  markRead: (room: string, through?: LogPosition | null) => void;
  /** The rooms the reader starred, from their own state. */
  starred: ReadonlySet<string>;
  /** Star a room, or take its star away. */
  star: (room: string, on: boolean) => void;
  /** What waits in the Rooms panel's views, or null before it is read. */
  counts: ReaderCounts | null;
  /**
   * How the reader narrows and orders their rooms: one choice for the pinned
   * panel, the slid-in one and the keys that step between rooms.
   */
  list: RoomListOptions;
  setList: (next: RoomListOptions) => void;
}

const ChatFrameContext = createContext<ChatFrame | null>(null);

export function useChatFrame(): ChatFrame {
  const frame = useContext(ChatFrameContext);
  if (!frame) throw new Error("useChatFrame outside the Chatlet screen");
  return frame;
}

export const ChatFrameProvider = ChatFrameContext.Provider;

/**
 * The room the conversation column is on: its detail, read ONCE by the frame
 * for the top bar, the room and every pane about it.
 */
export interface OpenRoom {
  id: string;
  /** `chat_channel`, refetched by the frame on every live frame in the room. */
  detail: QueryResult<ChatChannelDetail>;
  /** The room's row in the rail, absent for a room the reader is not in. */
  summary?: ChatChannelSummary | undefined;
  /** The detail's channel, else the rail's, else nothing yet. */
  channel?: ChatChannel | undefined;
  /** What the room is called, without a `#` (`rooms.ts`'s `roomTitle`). */
  title: string;
  /** What a sentence calls it: `#general`, or who a conversation is with. */
  where: string;
}

/** What the trail and the tab call a room the engine says is not there. */
export const MISSING_ROOM_TITLE = "Room not found";

/**
 * Whether the open room is one the engine says is not there for this reader:
 * removed, never made, a mistyped address, or private to people they are not
 * among, which `not_found` does not tell apart. One reading for the room, the
 * top bar and the page's title.
 */
export function roomMissing(open: OpenRoom | null): boolean {
  return open !== null && !open.channel && open.detail.error === "not_found";
}

const OpenRoomContext = createContext<OpenRoom | null>(null);

/** The open room, or null when the conversation column is not on one. */
export function useOpenRoom(): OpenRoom | null {
  return useContext(OpenRoomContext);
}

export function OpenRoomProvider({
  room,
  children,
}: {
  room: OpenRoom | null;
  children: ReactNode;
}) {
  return <OpenRoomContext.Provider value={room}>{children}</OpenRoomContext.Provider>;
}
