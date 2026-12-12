/**
 * [readBound] (`readBound.tsx`) on a screen that asks once per render: its
 * tripwire fails the case at the first read past the bound, in its own words,
 * though the screen goes on past an ask that fails, rather than leave the
 * screen asking inside `act` until the worker runs out of memory.
 */

import { cleanup, render } from "@testing-library/react";
import { useEffect, useState } from "react";
import { afterEach, expect, test } from "vitest";

import { readBound } from "./readBound.tsx";
import { settled } from "./settle.ts";

afterEach(() => {
  cleanup();
});

/**
 * Asks once per render, and renders again with each answer, `asks` times in
 * all. An ask that fails is passed over like one answered, as a screen goes on
 * past a read that failed.
 */
function AsksEachRender({ ask, asks }: { ask: () => Promise<void>; asks: number }) {
  const [answered, setAnswered] = useState(0);
  useEffect(() => {
    if (answered === asks) return;
    let live = true;
    const next = () => {
      if (live) setAnswered(answered + 1);
    };
    ask().then(next, next);
    return () => {
      live = false;
    };
  }, [answered, ask, asks]);
  return null;
}

// THE SCREEN STOPS THREE ASKS PAST THE BOUND, so a tripwire gone or moved
// fails the case rather than hanging it. Mutations: never trip, trip a read
// early or late, or throw from the read itself, which the screen's ask goes
// on past, and the case fails.
test("a screen that asks once per render fails its case at the first read past the bound", async () => {
  const most = 4;
  const bound = readBound("the board", most);
  const ask = async () => bound.read();
  render(
    <>
      <AsksEachRender ask={ask} asks={most + 3} />
      {bound.tripwire}
    </>,
  );
  await expect(settled(bound.reads)).rejects.toThrow(
    `the board was read ${most + 1} times, past the ${most} this case makes`,
  );
  expect(bound.reads(), "no read after the one past the bound").toBe(most + 1);
});
