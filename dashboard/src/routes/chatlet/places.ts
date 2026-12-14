/**
 * Where a reader is in Chatlet, as an address: a place, the pane over it, and
 * the one way each is spelled and read back. A module apart from the
 * navigation that moves a reader between them (`nav.tsx`), as Gitlet's
 * addresses are (`routes/gitlet/paths.ts`), so a reader that only links to a
 * place, Home's widgets among them, fetches none of the screen.
 *
 * # Everything is an address
 *
 * A PLACE is a path under `#/chatlet`: a room (`#/chatlet/{id}`), or one of the
 * views beside the rooms (`activity`, `dms`, `threads`, `drafts`, `saved`,
 * `search`, `browse`, `new`). The bare `#/chatlet` is no place of its own: it is
 * Activity, Chatlet's landing, said differently ([placeOf]). A PANE is ONE
 * query parameter, `pane`, on whatever place the reader is at: a thread, a
 * room's details, a profile, or a catch up. One parameter rather than one per
 * kind, so two panes can never be open at once by construction rather than by
 * a precedence rule; and an address rather than component state, so Back
 * closes a pane, a reload keeps it, and a thread is a link somebody can hand
 * to a colleague from any place, not only from inside its room.
 *
 * Every link and every move is built by [placeHref] and by `nav.tsx`'s
 * `ChatNav`, so a place is spelled one way in the whole chunk: two spellings
 * of one address are two addresses that can come to disagree about where a
 * reader is.
 */

import { href } from "~/app/router.tsx";
import { mintedID, type ChatView } from "~/app/routes.ts";

// ---------------------------------------------------------------------------
// Places and panes
// ---------------------------------------------------------------------------

/** Where the conversation column is. */
export type ChatPlace =
  /** A room. `message` is the one a link landed on, drawn flashed. */
  | { kind: "room"; id: string; message?: string | undefined }
  /** `item` is the activity open beside the list, by its key. */
  | { kind: "activity"; item?: string | undefined }
  /** Direct messages: every conversation, and `room` open beside them. */
  | { kind: "dms"; room?: string | undefined }
  | { kind: "threads" }
  | { kind: "drafts" }
  | { kind: "saved" }
  /** `room` narrows the search to one room ("Search this room"). */
  | { kind: "search"; q?: string | undefined; room?: string | undefined }
  | { kind: "browse" }
  /** A new message, with the people or agents already chosen. */
  | { kind: "new"; to?: readonly string[] | undefined };

/** The four tabs of a room's details pane. */
export type DetailsTab = "about" | "members" | "shared" | "notifications";

export const DETAILS_TABS: readonly DetailsTab[] = ["about", "members", "shared", "notifications"];

/** Whether Catch up reads what is unread, or summarizes a room read through. */
export type CatchUpMode = "catchup" | "summarize";

/** What the pane beside the conversation (or over it, on a narrow screen) holds. */
export type ChatPane =
  | { kind: "thread"; room: string; root: string }
  | { kind: "details"; room: string; tab: DetailsTab }
  | { kind: "profile"; handle: string }
  | { kind: "catchup"; room: string; mode: CatchUpMode };

// ---------------------------------------------------------------------------
// Addresses
// ---------------------------------------------------------------------------

/** The query parameter a pane is kept in. */
export const PANE_PARAM = "pane";

/**
 * The separator inside a pane's value. A room is a uuid and a message id is
 * one, and a seat handle is a slug, so none of them can hold it.
 */
const SEP = ":";

/** A pane, as its parameter spells it. */
export function paneParam(pane: ChatPane): string {
  switch (pane.kind) {
    case "thread":
      return ["thread", pane.room, pane.root].join(SEP);
    case "details":
      return ["details", pane.room, pane.tab].join(SEP);
    case "profile":
      return ["profile", pane.handle].join(SEP);
    case "catchup":
      return [pane.mode, pane.room].join(SEP);
  }
}

/**
 * The pane a parameter names, or null for one that names nothing this build
 * draws: a hand-edited address lands on the place without a pane rather than
 * on a pane that cannot be filled.
 */
export function paneOf(raw: string | null): ChatPane | null {
  if (!raw) return null;
  const [kind, first = "", second = ""] = raw.split(SEP);
  // A ROOM AND A ROOT IN THE ENGINE'S SPELLING ([mintedID]), as the room's
  // own place is: a pane flushes read state under them.
  const room = mintedID(first);
  switch (kind) {
    case "thread":
      return first && second ? { kind: "thread", room, root: mintedID(second) } : null;
    case "details":
      return first && (DETAILS_TABS as readonly string[]).includes(second)
        ? { kind: "details", room, tab: second as DetailsTab }
        : null;
    case "profile":
      return first ? { kind: "profile", handle: first } : null;
    case "catchup":
    case "summarize":
      return first ? { kind: "catchup", room, mode: kind } : null;
    default:
      return null;
  }
}

/** The room a pane belongs to, or "" for one that belongs to none (a profile). */
export function paneRoom(pane: ChatPane): string {
  return pane.kind === "profile" ? "" : pane.room;
}

/**
 * The place an address names, from what the router parsed (`app/routes.ts`)
 * and the query beside it.
 *
 * THE BARE `#/chatlet` NAMES ACTIVITY, Chatlet's landing, or with `dm=` (a
 * seat's page and peek ask for a direct message that way) New message with
 * that seat chosen. Neither is a place of its own: the frame replaces the
 * address with the place's own spelling ([placePath]), so Back never lands on
 * a spelling the reader did not choose.
 */
export function placeOf(
  where: { id?: string | undefined; view?: ChatView | undefined },
  query: URLSearchParams,
): ChatPlace {
  // EVERY ID IN THE ENGINE'S SPELLING ([mintedID]): the router gives the
  // room's already, and a room or a message in the query is read here.
  const id = (key: string) => mintedID(query.get(key) ?? "") || undefined;
  if (where.id) return { kind: "room", id: mintedID(where.id), message: id("message") };
  switch (where.view) {
    case undefined: {
      const dm = query.get("dm");
      return dm ? { kind: "new", to: [dm] } : { kind: "activity" };
    }
    case "activity":
      return { kind: "activity", item: query.get("item") || undefined };
    case "dms":
      return { kind: "dms", room: id("room") };
    case "search":
      return {
        kind: "search",
        q: query.get("q") || undefined,
        room: id("in"),
      };
    case "new": {
      const to = (query.get("to") ?? "").split(",").filter(Boolean);
      return to.length > 0 ? { kind: "new", to } : { kind: "new" };
    }
    default:
      return { kind: where.view };
  }
}

/** The path a place lives at. */
export function placePath(place: ChatPlace): string[] {
  return place.kind === "room" ? ["chatlet", place.id] : ["chatlet", place.kind];
}

/** The query a place and a pane carry, with no empty parameter in it. */
export function placeQuery(place: ChatPlace, pane: ChatPane | null = null): Record<string, string> {
  const query: Record<string, string> = {};
  if (place.kind === "room" && place.message) query.message = place.message;
  if (place.kind === "activity" && place.item) query.item = place.item;
  if (place.kind === "dms" && place.room) query.room = place.room;
  if (place.kind === "search") {
    if (place.q) query.q = place.q;
    if (place.room) query.in = place.room;
  }
  if (place.kind === "new" && place.to && place.to.length > 0) query.to = place.to.join(",");
  if (pane) query[PANE_PARAM] = paneParam(pane);
  return query;
}

/** An anchor's href for a place and, optionally, a pane over it. */
export function placeHref(place: ChatPlace, pane: ChatPane | null = null): string {
  return href(placePath(place), placeQuery(place, pane));
}

/** Whether two places are the same screen, ignoring a flashed message. */
export function samePlace(a: ChatPlace, b: ChatPlace): boolean {
  if (a.kind !== b.kind) return false;
  if (a.kind === "room" && b.kind === "room") return a.id === b.id;
  return placeHref(a) === placeHref(b);
}

/**
 * The room a place holds open, or "" for none: a room, or the conversation
 * open beside Direct messages. What acts on "the open room" (its scope, its
 * detail, the top bar's actions, a pane about it) asks this, so a
 * conversation opened in the page is the same open room as one opened alone.
 */
export function openRoomOf(place: ChatPlace): string {
  if (place.kind === "room") return place.id;
  if (place.kind === "dms") return place.room ?? "";
  return "";
}

/**
 * Which pane survives a move to `place`.
 *
 * A PROFILE IS NOBODY'S ROOM, so it stays wherever the reader goes: they were
 * reading about a person, and the person did not change. A pane that belongs
 * to a room stays only while the reader is in THAT room; arriving anywhere
 * else would leave a thread open beside a conversation it was not said in.
 */
export function paneAfter(pane: ChatPane | null, place: ChatPlace): ChatPane | null {
  if (!pane) return null;
  const room = paneRoom(pane);
  if (room === "") return pane;
  return openRoomOf(place) === room ? pane : null;
}
