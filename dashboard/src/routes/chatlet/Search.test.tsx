/**
 * Searching Chatlet: messages, people and rooms, as the reader types.
 *
 * THE INVARIANTS: messages are the engine's ranking over every room the reader
 * may read, narrowed only by the engine (In, From), and said with their
 * denominator; a partial index is never "nothing matched"; a phrase past the
 * engine's bound is never sent, nor one holding no word the index keeps; a
 * search that left older messages unread says so and how to reach them; a
 * full page says there may be more; the Who filter narrows the page the
 * engine ranked and says so; a refusal is said in the engine's own words.
 */

import { act, cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";

import { CHAT_SEARCH_PAGE } from "~/contract/chat.ts";
import { SEARCH_QUERY_MAX, SEARCH_TERM_MIN } from "~/contract/wire.ts";
import { QueryError } from "~/protocol/index.ts";
import { pick } from "~/testing.tsx";
import { CHAT_ORG, SERVED } from "~/test/chatAccess.ts";
import { settled } from "~/test/settle.ts";

import { mountView } from "./frameKit.tsx";
import {
  FULL_PAGE,
  SCOPE_HELP,
  SearchView,
  TOO_SHORT,
  leftUnread,
  searchesMessages,
} from "./Search.tsx";

const hit = (id: string, author: string, snippet: string, matched: string[] = []) => ({
  message_id: id,
  channel_id: "room-1",
  author,
  snippet,
  matched,
  at: "2026-10-30T09:00:00Z",
  score: 1,
});

const ANSWER = (hits: unknown[], extra: Record<string, unknown> = {}) => ({
  hits,
  searched: 3,
  read_level: "session",
  position: SERVED.position,
  ...extra,
});

const ROOMS = {
  ...SERVED,
  rooms: [
    {
      channel: { v: 1, id: "room-1", kind: "public", name: "launch", created_at: "" },
      members: 4,
    },
  ],
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "#/";
});

function mount(q: string, answer?: (what: string, params?: Record<string, unknown>) => unknown) {
  const asked: Record<string, unknown>[] = [];
  const mounted = mountView(<SearchView />, {
    hash: `#/chatlet/search?q=${encodeURIComponent(q)}`,
    answer: async (what, params) => {
      if (what === "chat_search") asked.push(params ?? {});
      if (answer) return answer(what, params);
      if (what === "chat_search") return ANSWER([hit("m-1", "bo", "the date moved to Thursday")]);
      if (what === "chat_rooms") return ROOMS;
      if (what === "chat_channels")
        return { ...SERVED, read_state: true, waiting: [], waiting_capped: false, channels: [] };
      return {};
    },
  });
  act(() => mounted.store.applyOrg(CHAT_ORG as never));
  return { ...mounted, asked };
}

describe("messages", () => {
  test("a search is the engine's ranking, said with how many rooms it ran over", async () => {
    const { asked } = mount("launch");
    expect(await screen.findByText(/the date moved to Thursday/)).toBeTruthy();
    expect(asked[0]).toMatchObject({ q: "launch", limit: CHAT_SEARCH_PAGE });
    expect(screen.getByText(/Searched 3 rooms\./)).toBeTruthy();
    // A HIT IN A ROOM THE READER IS NOT IN IS NAMED from the rooms they may read.
    expect(screen.getByText(/#launch/)).toBeTruthy();
  });

  // THE MARKS ARE THE ENGINE'S: a search of "moving" finds "moved", which it
  // begins no word of. Mutation: mark the words typed, and nothing is.
  test("a hit marks what the engine matched in it, whatever form was typed", async () => {
    mount("moving", async (what) =>
      what === "chat_search"
        ? ANSWER([hit("m-1", "bo", "the date moved to Thursday", ["moved"])])
        : what === "chat_rooms"
          ? ROOMS
          : {},
    );
    expect((await screen.findByText("moved")).tagName).toBe("MARK");
    expect(document.querySelectorAll(".chat-hit__body mark")).toHaveLength(1);
  });

  // Mutation: leave `whole` out, and the start of "Google" is marked as well.
  test("a hit marks the word that matched, never the start of a longer one", async () => {
    mount("go", async (what) =>
      what === "chat_search"
        ? ANSWER([hit("m-1", "bo", "Google says we go on Thursday", ["go"])])
        : what === "chat_rooms"
          ? ROOMS
          : {},
    );
    expect((await screen.findByText("go")).tagName).toBe("MARK");
    expect(document.querySelectorAll(".chat-hit__body mark")).toHaveLength(1);
  });

  test("From narrows the search at the engine, never by filtering a page here", async () => {
    const { asked } = mount("launch");
    await screen.findByText(/the date moved to Thursday/);
    pick(screen.getByRole("combobox", { name: /^from$/i }), /From: Bo Chen/);
    await waitFor(() => expect(asked.some((p) => p.author === "bo")).toBe(true));
  });

  test("the Who filter narrows the engine's page and says so", async () => {
    mount("launch", async (what) =>
      what === "chat_search"
        ? ANSWER([hit("m-1", "bo", "from a person"), hit("m-2", "ops", "from an agent")])
        : what === "chat_rooms"
          ? ROOMS
          : {},
    );
    await screen.findByText("from an agent");
    fireEvent.click(screen.getByRole("radio", { name: /^agents$/i }));
    await waitFor(() => expect(screen.queryByText("from a person")).toBeNull());
    expect(screen.getByText(/Showing the 1 of the best 2 matches/)).toBeTruthy();
  });

  test("a full page says there may be more", async () => {
    const hits = Array.from({ length: CHAT_SEARCH_PAGE }, (_, i) =>
      hit(`m-${i}`, "bo", `hit ${i}`),
    );
    mount("launch", async (what) => (what === "chat_search" ? ANSWER(hits) : {}));
    expect(await screen.findByText(new RegExp(FULL_PAGE.slice(0, 30)))).toBeTruthy();
  });

  test("an empty ranking from an index still building says so, not that nothing matched", async () => {
    mount("launch", async (what) => (what === "chat_search" ? ANSWER([], { building: true }) : {}));
    expect(await screen.findByText(/Still indexing/)).toBeTruthy();
    expect(screen.queryByText("No messages match")).toBeNull();
  });

  // A WORD SAID ALL THE TIME IS NOT LOOKED FOR IN EVERY MESSAGE. Mutation: drop
  // the line, and a short answer reads as every match there is.
  test("a search that left older messages unread says so, with hits and with none", async () => {
    const cut = { words: ["rollback", "deploy"], since: "2025-03-03T10:04:00Z" };
    const { asked } = mount("deploy rollback", async (what) =>
      what === "chat_search"
        ? ANSWER([hit("m-1", "bo", "the deploy is out")], { cut })
        : what === "chat_rooms"
          ? ROOMS
          : {},
    );
    expect(await screen.findByText("the deploy is out", { exact: false })).toBeTruthy();
    const said = screen.getByText(/may be missing/).textContent;
    expect(said).toContain("Mar 3, 2025");
    expect(said).toContain("“rollback” or “deploy”");
    expect(said).toContain("pick a room, pick a person or add a rarer word");
    // THE WAY ALREADY TAKEN IS NOT OFFERED AGAIN.
    pick(screen.getByRole("combobox", { name: /^from$/i }), /From: Bo Chen/);
    await waitFor(() => expect(asked.some((p) => p.author === "bo")).toBe(true));
    await waitFor(() =>
      expect(screen.getByText(/may be missing/).textContent).toContain(
        "To look further back, pick a room or add a rarer word.",
      ),
    );

    cleanup();
    mount("deploy", async (what) => (what === "chat_search" ? ANSWER([], { cut }) : {}));
    expect(await screen.findByText(/may be missing/)).toBeTruthy();
    expect(screen.getByText("No recent messages match")).toBeTruthy();
    expect(screen.queryByText("No messages match")).toBeNull();
  });

  // A LONG QUESTION IS NOT READ BACK. Mutation: name every word.
  test("a notice about many common words names three and counts the rest", () => {
    const said = leftUnread(
      { words: ["what", "did", "we", "decide", "about"], since: "2025-03-03T10:04:00Z" },
      { room: "", from: "", now: Date.parse("2026-03-03T10:04:00Z") },
    );
    expect(said).toContain("many say “what”, “did”, “we” or 2 more of your words, and");
  });

  test("a phrase past the search bound is not asked, and the screen says why", async () => {
    const { asked } = mount("l".repeat(SEARCH_QUERY_MAX + 1));
    expect(await screen.findByText(/too long for a search/)).toBeTruthy();
    expect(asked).toEqual([]);
    expect(screen.queryByText("No messages match")).toBeNull();
  });

  // A WORD SHORTER THAN THE INDEX KEEPS IS DROPPED FROM THE QUERY, so a query
  // of nothing longer looks for nothing. Mutation: send it anyway and this
  // goes red with an ask and "No messages match".
  test("a query holding no word the index keeps is not asked, and says how long one must be", async () => {
    const { asked, socket } = mount("a");
    expect(await screen.findByText(TOO_SHORT)).toBeTruthy();
    expect(TOO_SHORT).toContain(`at least ${SEARCH_TERM_MIN} letters`);
    await settled(() => socket.query.mock.calls.length);
    expect(asked).toEqual([]);
    expect(screen.queryByText("No messages match")).toBeNull();
    // NO ZERO ON A TAB NOTHING WAS ASKED FOR, while People still counts.
    expect(screen.getByRole("tab", { name: /^messages$/i })).toBeTruthy();
  });

  test("a word is what the index splits out and keeps, measured as the index measures it", () => {
    expect(searchesMessages("a")).toBe(false);
    expect(searchesMessages("a b c")).toBe(false);
    expect(searchesMessages("a-b")).toBe(false);
    expect(searchesMessages("go")).toBe(true);
    expect(searchesMessages("a k8s")).toBe(true);
    // IN BYTES, as the index counts: one letter outside ASCII is a word.
    expect(searchesMessages("é")).toBe(true);
  });

  // ANY WORD RANKS A MESSAGE, so fewer words never find more. Mutation: say
  // "Try fewer words" again and this goes red.
  test("nothing matching says to try other words, and to widen only a narrowed search", async () => {
    mount("zebra", async (what) => (what === "chat_search" ? ANSWER([]) : {}));
    expect(
      await screen.findByText(/Searched 3 rooms you can read\. Try other words\.$/),
    ).toBeTruthy();
    expect(screen.queryByText(/fewer words/)).toBeNull();
  });

  test("a refusal is said in the engine's own words", async () => {
    const sentence = "q is too short to rank";
    mount("launch", async (what) => {
      if (what === "chat_search") throw new QueryError("bad_params", null, sentence);
      return {};
    });
    expect(await screen.findByText(new RegExp(sentence))).toBeTruthy();
  });
});

describe("people and rooms", () => {
  test("People lists the seats whose words match, and a person opens their profile", async () => {
    mount("bo");
    fireEvent.click(await screen.findByRole("tab", { name: /^people/i }));
    fireEvent.click(await screen.findByRole("button", { name: /Bo Chen/ }));
    await waitFor(() => expect(decodeURIComponent(location.hash)).toContain("pane=profile:bo"));
  });

  // EACH TAB SAYS HOW IT SEARCHES, and only Messages carries the Who filter:
  // it narrows a message's author, and on the People tab its "People" option
  // repeated the tab while the help line spoke of rooms.
  test("before a word is typed each tab says how it searches; only Messages has Who", async () => {
    mount("");
    expect(await screen.findByText(SCOPE_HELP.messages)).toBeTruthy();
    expect(screen.getByRole("radio", { name: /^agents$/i })).toBeTruthy();
    fireEvent.click(screen.getByRole("tab", { name: /^people/i }));
    expect(await screen.findByText(SCOPE_HELP.people)).toBeTruthy();
    expect(screen.queryByText(SCOPE_HELP.messages)).toBeNull();
    expect(screen.queryByRole("radio", { name: /^agents$/i })).toBeNull();
    fireEvent.click(screen.getByRole("tab", { name: /^rooms/i }));
    expect(await screen.findByText(SCOPE_HELP.rooms)).toBeTruthy();
  });

  test("Rooms lists the rooms the reader may read whose name or topic matches", async () => {
    mount("laun");
    fireEvent.click(await screen.findByRole("tab", { name: /^rooms/i }));
    expect(await screen.findByText("launch")).toBeTruthy();
  });
});
