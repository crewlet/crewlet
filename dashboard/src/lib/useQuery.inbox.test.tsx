/**
 * A seat's inbox push asks a read again as every push's move does
 * (`useQuery`'s `refetchOnInboxOf`, through `refetchOnMove`'s path): at once
 * when no ask is out, and otherwise once after the ask out, however many frames
 * came while it was out, so a burst never keeps an answer from landing. So
 * does a push the caller follows itself (`moved`). A frame for another seat
 * asks nothing, and a write from this tab still cancels the ask out and asks
 * at the floor it raised. The poll never comes round: the clock is faked and
 * never moved, so every ask is a frame's, a move's or a write's. Each case
 * states the most asks it makes, and its fake engine fails it past them
 * (`test/readBound.tsx`).
 */

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { ClientContext } from "./store-hooks.ts";
import { useQuery } from "./useQuery.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { session } from "~/protocol/session.ts";
import { readBound } from "~/test/readBound.tsx";
import { settled } from "~/test/settle.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

/** What a push the reading's caller follows itself calls: its `moved`. */
let follow: () => void = () => {};

/** Ana's unread notices, read as her Inbox, its badge and Home's widget read them. */
function Unread() {
  const { data, moved } = useQuery(
    "inbox",
    { handle: "ana", unread: true },
    { pollMs: 30_000, refetchOnInboxOf: "ana" },
  );
  follow = moved;
  return <p aria-label="unread">{(data?.notices ?? []).map((n) => n.record_id).join(" ")}</p>;
}

const drawn = () => screen.getByLabelText("unread").textContent;

/**
 * Mount [Unread] over an engine whose record holds `notices` when an ask is
 * answered. An ask sent while `hold` is on waits for [answer], or rejects
 * with its signal's reason once given up on, as the socket's does; one past
 * `most` fails the case.
 */
async function mount(most: number) {
  const store = new Store();
  const socket = new LiveSocket(store);
  const bound = readBound("ana's inbox", most);
  const engine = {
    notices: ["n-1"],
    hold: false,
    held: [] as (() => void)[],
    asks: [] as { params: Record<string, unknown>; signal: AbortSignal | undefined }[],
  };
  socket.query = ((
    what: string,
    params?: Record<string, unknown>,
    _waitMs?: number,
    signal?: AbortSignal,
  ): Promise<unknown> => {
    if (what !== "inbox") {
      return Promise.reject(new Error(`these cases ask nothing but the inbox: ${what}`));
    }
    bound.read();
    engine.asks.push({ params: params ?? {}, signal });
    const answer = () => ({ notices: engine.notices.map((record_id) => ({ record_id })) });
    if (!engine.hold) return Promise.resolve(answer());
    return new Promise((resolve, reject) => {
      signal?.addEventListener("abort", () => reject(signal.reason));
      engine.held.push(() => resolve(answer()));
    });
  }) as typeof socket.query;
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Unread />
      {bound.tripwire}
    </ClientContext.Provider>,
  );
  await settled(bound.reads);
  return {
    engine,
    reads: bound.reads,
    /** The engine pushes `inbox_changed` for `seat`, and whatever it asks has been asked. */
    push: async (seat: string) => {
      await act(async () => store.applyInboxChanged({ handle: seat }));
      await settled(bound.reads);
    },
    /** A push the caller follows itself moves the record, and whatever it asks has been asked. */
    move: async () => {
      await act(async () => follow());
      await settled(bound.reads);
    },
    /** The held asks are answered, from the record as it stands now. */
    answer: async () => {
      const held = engine.held.splice(0);
      await act(async () => held.forEach((answer) => answer()));
      await settled(bound.reads);
    },
  };
}

// A FRAME WITH NO ASK OUT ASKS AT ONCE, and the screen draws what moved with
// the clock never moved by a poll.
//
// Mutation: count the frame as a move without asking for it, and the screen
// keeps the notices it had until the poll.
test("a frame for the watched seat asks at once when no ask is out", async () => {
  const page = await mount(2);
  expect(drawn()).toBe("n-1");
  page.engine.notices = ["n-1", "n-2"];
  await page.push("ana");
  expect(page.reads(), "one ask at mount and one for the frame").toBe(2);
  expect(drawn()).toBe("n-1 n-2");
});

// A FRAME FOR ANOTHER SEAT ASKS NOTHING: it moves the same slice of the store,
// and only the watched seat's count is this read's.
//
// Mutation: ask on every frame the slice takes, and bob's frame is a second
// ask.
test("a frame for another seat asks nothing", async () => {
  const page = await mount(2);
  await page.push("bob");
  expect(page.reads(), "a frame for bob, whose inbox this read is not").toBe(1);
  await page.push("ana");
  expect(page.reads(), "and one for ana, whose it is").toBe(2);
});

// FRAMES THAT COME WHILE AN ASK IS OUT COST ONE ASK AFTER IT, and the ask out
// lands. It was sent before them, so its answer may not hold them; giving it
// up for a new ask on each frame kept a seat's inbox unread for as long as its
// frames came faster than an ask's round trip.
//
// Mutations: ask again on each frame whatever is out, and the burst's fourth
// frame is the fifth ask, past the case's four; drop the ask after the one
// out, and the screen keeps what that ask found.
test("a burst of frames while an ask is out costs one ask after it, and each answer lands", async () => {
  const page = await mount(4);
  page.engine.hold = true;
  for (let frame = 0; frame < 4; frame++) await page.push("ana");
  expect(page.reads(), "the first frame's ask, still out").toBe(2);
  page.engine.notices = ["n-1", "n-2"];
  await page.answer();
  expect(drawn(), "the ask out lands though frames came while it was out").toBe("n-1 n-2");
  expect(page.reads(), "one ask after it, for the frames it was sent before").toBe(3);
  await page.push("ana");
  await page.push("ana");
  page.engine.notices = ["n-1", "n-2", "n-3"];
  page.engine.hold = false;
  await page.answer();
  expect(drawn()).toBe("n-1 n-2 n-3");
  expect(page.reads(), "and one after that, for the frames that came while it was out").toBe(4);
});

// A PUSH THE CALLER FOLLOWS ITSELF IS A MOVE TOO (`moved`: a chat frame, an
// artifact room's hint, a turn's events): asked at once with no ask out, and
// the moves that come while one is out cost one ask after it, which lands.
// Asked through `refetch`, which gives the ask out up, a room whose frames came
// faster than a read's round trip was never read again until they stopped.
//
// Mutations: give the ask out up on each move, and the burst's last move is a
// fifth ask, past the case's four; drop the ask after the one out, and the
// case is one ask short.
test("a caller's moves while an ask is out cost one ask after it, and each answer lands", async () => {
  const page = await mount(4);
  page.engine.notices = ["n-1", "n-2"];
  await page.move();
  expect(page.reads(), "one ask at mount and one for the move").toBe(2);
  expect(drawn()).toBe("n-1 n-2");
  page.engine.hold = true;
  for (let move = 0; move < 3; move++) await page.move();
  expect(page.reads(), "the first move's ask, still out").toBe(3);
  page.engine.notices = ["n-1", "n-2", "n-3"];
  page.engine.hold = false;
  await page.answer();
  expect(drawn(), "the ask out lands though moves came while it was out").toBe("n-1 n-2 n-3");
  expect(page.reads(), "and one ask after it, for the moves it was sent before").toBe(4);
});

// A WRITE FROM THIS TAB STILL CANCELS THE ASK OUT, and asks at once at the
// floor it raised: the ask out was sent below that floor, so its answer is
// stale by construction. The frame that came before the write is answered by
// the write's ask, which was sent after it.
//
// Mutation: hear the write as a move, and the ask out is kept and nothing is
// asked at the floor until it lands.
test("a write from this tab cancels the ask out and asks at its floor", async () => {
  const page = await mount(3);
  page.engine.hold = true;
  await page.push("ana");
  expect(page.reads(), "the frame's ask, still out").toBe(2);
  const out = page.engine.asks[1]!;
  await act(async () => void session.written("tracker", "CREWLET_TRACKER_LOG@1:7", []));
  await settled(page.reads);
  expect(out.signal?.aborted, "the ask out, sent below the write's floor, is cancelled").toBe(true);
  expect(page.reads(), "and asked again at once").toBe(3);
  expect(page.engine.asks[2]!.params).toMatchObject({
    read_level: "session",
    min_position: ["CREWLET_TRACKER_LOG@1:7"],
  });
  page.engine.notices = ["n-1", "n-2"];
  page.engine.hold = false;
  await page.answer();
  expect(drawn()).toBe("n-1 n-2");
  expect(page.reads(), "nothing after the write's ask, which was sent after the frame").toBe(3);
});
