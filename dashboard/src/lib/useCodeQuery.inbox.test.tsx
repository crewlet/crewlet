/**
 * A seat's inbox push asks a code question again as it asks `useQuery`'s
 * (`useCodeQuery`'s `refetchOnInboxOf`): at once when no ask is out, and
 * otherwise once after the ask out has landed, however many frames came while
 * it was out, so a burst never keeps an answer from landing. A frame for
 * another seat asks nothing. The poll never comes round: the clock is faked
 * and never moved, so every ask is the mount's or a frame's. Each case states
 * the most asks it makes, and its fake engine fails it past them
 * (`test/readBound.tsx`).
 */

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { ClientContext } from "./store-hooks.ts";
import { useCodeQuery } from "./useCodeQuery.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { readBound } from "~/test/readBound.tsx";
import { settled } from "~/test/settle.ts";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

const POSITION = { stream: "CREWLET_CODE_LOG", generation: 1, seq: 9 };

/** The changes asking ana's review, as My work's list and Home's card read them. */
function Reviews() {
  const { data } = useCodeQuery(
    "code_changes",
    { needs: "review", reviewer: "ana" },
    { pollMs: 60_000, refetchOnInboxOf: "ana" },
  );
  return <p aria-label="reviews">{(data?.changes ?? []).map((c) => c.id).join(" ")}</p>;
}

const drawn = () => screen.getByLabelText("reviews").textContent;

/**
 * Mount [Reviews] over an engine whose listing holds `changes` when an ask is
 * answered. An ask sent while `hold` is on waits for [answer], or rejects with
 * its signal's reason once given up on, as `fetch` does; one past `most` fails
 * the case.
 */
async function mount(most: number) {
  const store = new Store();
  const socket = new LiveSocket(store);
  const bound = readBound("ana's reviews", most);
  const engine = {
    changes: ["c-1"],
    hold: false,
    held: [] as (() => void)[],
  };
  const listing = () =>
    engineJson(
      { changes: engine.changes.map((id) => ({ id })), position: POSITION, level: "session" },
      200,
    );
  vi.stubGlobal(
    "fetch",
    vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      bound.read();
      if (!engine.hold) return Promise.resolve(listing());
      const signal = init?.signal;
      return new Promise<Response>((resolve, reject) => {
        signal?.addEventListener("abort", () => reject(signal.reason));
        engine.held.push(() => resolve(listing()));
      });
    }),
  );
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Reviews />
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
    /** The held asks are answered, from the listing as it stands now. */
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
// Mutation: drop the frame's ask, and the screen keeps the changes it had
// until the poll.
test("a frame for the watched seat asks at once when no ask is out", async () => {
  const page = await mount(2);
  expect(drawn()).toBe("c-1");
  page.engine.changes = ["c-1", "c-2"];
  await page.push("ana");
  expect(page.reads(), "one ask at mount and one for the frame").toBe(2);
  expect(drawn()).toBe("c-1 c-2");
});

// A FRAME FOR ANOTHER SEAT ASKS NOTHING: it moves the same slice of the store,
// and only the watched seat's count is this question's.
//
// Mutation: ask on every frame the slice takes, and bob's frame is a second
// ask.
test("a frame for another seat asks nothing", async () => {
  const page = await mount(2);
  await page.push("bob");
  expect(page.reads(), "a frame for bob, whose reviews these are not").toBe(1);
  await page.push("ana");
  expect(page.reads(), "and one for ana, whose they are").toBe(2);
});

// FRAMES THAT COME WHILE AN ASK IS OUT COST ONE ASK AFTER IT, and the ask out
// lands. It was sent before them, so its answer may not hold them; giving it up
// for a new ask on each frame kept the list unread for as long as its frames
// came faster than an ask's round trip.
//
// Mutations: ask again on each frame whatever is out, and the burst's fourth
// frame is the fifth ask, past the case's four; drop the ask after the one
// out, and the screen keeps what that ask found.
test("a burst of frames while an ask is out costs one ask after it, and each answer lands", async () => {
  const page = await mount(4);
  page.engine.hold = true;
  for (let frame = 0; frame < 4; frame++) await page.push("ana");
  expect(page.reads(), "the first frame's ask, still out").toBe(2);
  page.engine.changes = ["c-1", "c-2"];
  await page.answer();
  expect(drawn(), "the ask out lands though frames came while it was out").toBe("c-1 c-2");
  expect(page.reads(), "one ask after it, for the frames it was sent before").toBe(3);
  await page.push("ana");
  await page.push("ana");
  page.engine.changes = ["c-1", "c-2", "c-3"];
  page.engine.hold = false;
  await page.answer();
  expect(drawn()).toBe("c-1 c-2 c-3");
  expect(page.reads(), "and one after that, for the frames that came while it was out").toBe(4);
});
