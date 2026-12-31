/** How far a node's removal is, and what one comes to, in words. */

import { expect, test } from "vitest";

import { REMOVAL_STEPS, type NodeRemoval } from "~/contract/fleet.ts";
import {
  comesBack,
  comesTo,
  goesOn,
  isGoing,
  isRemoved,
  removalSentence,
  removalWord,
  staysDown,
} from "./nodeRemoval.ts";

function removal(over: Partial<NodeRemoval> = {}): NodeRemoval {
  return {
    node: "core-1",
    step: "moving",
    by: "ada",
    by_kind: "human",
    at: "2026-12-24T12:00:00Z",
    now: false,
    without_roles: false,
    without_copies: false,
    stays_out: false,
    copies: 3,
    since: "2026-12-24T12:00:00Z",
    ...over,
  };
}

// A STEP NOBODY HAS WORDS FOR draws an empty note, so each that the engine can say has some, and
// one that only a newer node knows is a removal all the same.
//
// Mutations: leave one of the engine's steps without words; take one that somebody has back, or one
// that is out, for one under way; have one started that the engine keeps down, as one is that ran
// again and goes once more, or none at all.
test("every step the engine can say has words, and says what the node is", () => {
  const is = (step: string) => {
    const of = removal({ step, stays_out: step === "leaving" || step === "out" });
    return [removalWord(of), isGoing(of), isRemoved(of), comesBack(of), staysDown(of)];
  };
  for (const step of REMOVAL_STEPS) {
    expect(removalSentence(removal({ step })), step).toMatch(/^(It(’s)?|Other nodes) .*\.$/);
  }
  expect(is("moving")).toEqual(["being removed", true, false, false, false]);
  expect(is("stopping")).toEqual(["being removed", true, false, false, true]);
  expect(is("leaving")).toEqual(["being removed", true, false, false, true]);
  expect(is("out")).toEqual(["removed", false, true, false, true]);
  expect(is("returning")).toEqual(["coming back", false, false, true, false]);
  expect(is("folding")).toEqual(["being removed", true, false, false, false]);
  expect(staysDown(removal({ stays_out: true }))).toBe(true);
  expect(staysDown(undefined)).toBe(false);
  expect(removalSentence(removal({ step: "folding" }))).toBe("");
});

// WHAT IS LEFT OF IT is what somebody watches, and what it waits for is what they may have to see to.
//
// Mutations: say the copies of a node that has none left; say of one that ends its work that it
// finishes it; leave out what it waits for, or say what is next of one that another comes before.
test("says what is left of it, and what it waits for", () => {
  const says = (over: Partial<NodeRemoval>) => removalSentence(removal(over));
  expect(says({ copies: 1 })).toBe("Other nodes are given 1 copy of what it keeps first.");
  expect(says({ copies: 0 })).toBe("It goes down next.");
  expect(says({ step: "stopping" })).toBe("It finishes its work and goes down.");
  expect(says({ step: "stopping", now: true })).toBe("It ends its work and goes down.");
  expect(says({ waits: "core-2 is full" })).toBe(
    "Other nodes are given 3 copies of what it keeps first. It waits: core-2 is full.",
  );
  expect(says({ step: "folding", waits: "core-2 is full" })).toBe("It waits: core-2 is full.");
  expect(says({ copies: 0, behind: "core-2" })).toBe("The removal of core-2 comes first.");
});

// Mutations: have one that waits for somebody, or for another one's removal, go on by itself; or one
// that is over.
test("one goes on by itself while it waits for nobody and none comes before it", () => {
  const goes = (over: Partial<NodeRemoval>) => goesOn(removal(over));
  expect(goes({})).toBe(true);
  expect(goes({ waits: "core-2 is full" })).toBe(false);
  expect(goes({ behind: "core-2" })).toBe(false);
  expect(goes({ step: "out" })).toBe(false);
});

// Mutations: say of a node that is down that it finishes its work; say how much others are given of
// one that has nothing to give; say that work is waited for which isn't.
test("a check says what others are given, what becomes of its work, and that it stays down", () => {
  const says = (over: { copies?: number; runs?: boolean }, now = false) =>
    comesTo(
      {
        removal: removal({ copies: over.copies ?? 0 }),
        again: false,
        runs: over.runs ?? true,
        bytes: 3 * 2 ** 30,
        warnings: [],
      },
      now,
    );
  const stays = "and nobody can start it until somebody has it back.";
  expect(says({ copies: 2 })).toBe(
    "Other nodes are given 2 copies of what it keeps first, 3.0 GiB in all. " +
      `Then it finishes its work and goes down, ${stays}`,
  );
  expect(says({})).toBe(`It finishes its work and goes down, ${stays}`);
  expect(says({}, true)).toBe(`It ends the work it runs and goes down, ${stays}`);
  expect(says({ runs: false, copies: 2 })).toBe(`It’s down already, ${stays}`);
});
