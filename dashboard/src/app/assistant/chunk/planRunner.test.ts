/**
 * The plan runner's own rules: what it does on each kind of step, its one
 * action a step until a press asks again, and how it backs off a watched step.
 */

import { afterEach, expect, test } from "vitest";
import type { AssistantPlanStep } from "~/contract/assistant.ts";
import type { HandedFile } from "~/lib/desktop/handoff.ts";
import {
  arm,
  armed,
  claim,
  failedOf,
  mayRun,
  noteFailed,
  noteSaved,
  onRevision,
  onRunner,
  proceededOn,
  resetRunnerForTest,
  runnerAct,
  runnerVersion,
  savedHere,
  sawDone,
  sawMarked,
  watchDelay,
  type StepFacts,
} from "./planRunner.ts";

afterEach(() => resetRunnerForTest());

const step = (over: Partial<AssistantPlanStep>): AssistantPlanStep => ({
  id: "s",
  title: "A step",
  where: "Crewlet",
  kind: "crewlet",
  state: "next",
  reopenable: false,
  ...over,
});

const identity = {
  seat: "growth",
  agent: "Growth",
  lane: "app_store_connect",
  lane_name: "App Store Connect",
};

const file = (at: "app" | "downloads"): HandedFile => ({
  fileId: "f-1",
  scopeId: "scope",
  kind: "app_store_connect",
  field: "identity:growth:app_store_connect",
  name: "AuthKey_TESTKEY001.p8",
  conversation: "c1",
  plan: "p1",
  step: "s",
  where: at === "app" ? { at: "app", until: 1 } : { at: "downloads" },
});

const facts = (over: Partial<StepFacts> = {}): StepFacts => ({
  goal: true,
  inReach: false,
  held: null,
  identity: null,
  listed: true,
  saved: false,
  ...over,
});

// EACH STEP IS THE RUNNER'S OR THE PERSON'S: a vendor step in reach is run in
// the browser until a run did it, then watched where it has a check; a key the
// app holds is saved, and a key step with none stays the runner's until that
// is final (the app's list answered, no save of its own being confirmed),
// then one it cannot do; a change is prepared or filled once; a step the plan
// sees done is watched; and a value to paste, a change to approve and a step
// only the person's word finishes are theirs. A run that found its step
// already so finished it, as a done run did.
// Mutation: watch a step with no watch, run again a step found already so,
// save a key the app no longer holds,
// hand a key step to the person before its list answered, or run a vendor
// step out of reach, and this fails.
test("the runner works only the steps it can, and leaves the rest to the person", () => {
  const outside = step({ kind: "outside", watch: "check" });
  expect(runnerAct(outside, facts({ inReach: true }))).toEqual({ kind: "browser" });
  expect(runnerAct(outside, facts())).toBeNull();
  const ran = { ...outside, run: { turn_id: "t", outcome: "done" as const, said: "", at: "" } };
  expect(runnerAct(ran, facts({ inReach: true }))).toEqual({ kind: "watch" });
  expect(runnerAct({ ...ran, watch: undefined }, facts({ inReach: true }))).toBeNull();
  // A RUN THAT FOUND THE STEP ALREADY SO finished it as a done run did; one
  // that ended not done leaves it to run again.
  const already = { ...ran, run: { ...ran.run, outcome: "already" as const } };
  expect(runnerAct(already, facts({ inReach: true }))).toEqual({ kind: "watch" });
  expect(runnerAct({ ...already, watch: undefined }, facts({ inReach: true }))).toBeNull();
  const undone = { ...ran, run: { ...ran.run, outcome: "not_done" as const } };
  expect(runnerAct(undone, facts({ inReach: true }))).toEqual({ kind: "browser" });

  const key = step({ watch: "read" });
  expect(runnerAct(key, facts({ held: file("app"), identity }))).toEqual({
    kind: "save_key",
    file: file("app"),
    identity,
  });
  // NO KEY HELD (its hold over, the app restarted): the runner waits until
  // that is final, then says it cannot save one.
  expect(runnerAct(key, facts({ held: file("downloads"), identity }))).toEqual({
    kind: "key_missing",
    identity,
  });
  expect(runnerAct(key, facts({ identity, listed: false }))).toEqual({
    kind: "key_wait",
    identity,
    saved: false,
  });
  expect(runnerAct(key, facts({ identity, saved: true }))).toEqual({
    kind: "key_wait",
    identity,
    saved: true,
  });
  // A STEP NO BROWSER STEP HANDS A KEY TO is the person's, with its Open.
  expect(runnerAct(key, facts())).toBeNull();
  expect(runnerAct(step({}), facts())).toBeNull();

  const change = step({ kind: "change", change: { tool: "t", summary: "s" } });
  expect(runnerAct(change, facts())).toEqual({ kind: "prepare" });
  expect(runnerAct(change, facts({ goal: false }))).toEqual({ kind: "fill" });
  const proposed = {
    ...change,
    change: { ...change.change!, proposal_state: "proposed" as const },
  };
  expect(runnerAct(proposed, facts())).toBeNull();

  expect(runnerAct(step({ kind: "check", watch: "check" }), facts())).toEqual({ kind: "watch" });
  expect(runnerAct(step({ kind: "check" }), facts())).toBeNull();
  expect(runnerAct(step({ kind: "crewlet", watch: "read" }), facts())).toBeNull();
  expect(runnerAct(step({ kind: "hand_off", watch: "check" }), facts())).toBeNull();
});

// A STEP ACTS ONCE, AND AGAIN ONLY AT A PRESS FOR IT: nothing is claimed
// before the person's press, a step's action is claimed once, a later step is
// claimed as it comes, and a press for one step lets that step, and no other,
// run again and clears why it last stopped. Mutation: claim before a press,
// claim twice, or let a press for one step re-arm another, and this fails.
test("a step's action runs once, and again only at a press of the person's for that step", () => {
  expect(armed("p1")).toBe(false);
  expect(claim("p1", "s", false)).toBe(false);
  arm("p1", { later: ["s"] });
  expect(claim("p1", "s", false)).toBe(true);
  expect(claim("p1", "s", false)).toBe(false);
  expect(claim("p1", "t", false)).toBe(true);
  noteFailed("p1", "t", "You did not confirm it’s you, so the key was not saved.");
  arm("p1", { own: ["t"] });
  expect(failedOf("p1", "t")).toBeUndefined();
  expect(claim("p1", "t", false)).toBe(true);
  // A STEP THAT RAN BEFORE, made current again by anything but a press for it.
  expect(claim("p1", "s", false)).toBe(false);
  arm("p1", { own: ["s"], later: ["t"] });
  expect(claim("p1", "s", false)).toBe(true);
  expect(claim("p1", "t", false)).toBe(true);
  expect(claim("p2", "s", false)).toBe(false);
});

// ONLY A PRESS ON THE STEP LIFTS THE ENGINE'S HOLD: a step the engine holds
// for a press runs at Continue, Try again or Do it again on it, never for a
// press that only asked for it as a step to come (Let Ask Crewlet do it, the
// steps after one done again), and asks made on an earlier revision are
// forgotten. Mutation: let any ask lift the hold, or keep asks across a
// revision, and this fails.
test("only a press on the step itself lifts the engine's hold, and a new revision forgets asks", () => {
  onRevision("p1", 1);
  arm("p1", { later: ["u"] });
  expect(mayRun("p1", "u", true)).toBe(false);
  expect(mayRun("p1", "u", false)).toBe(true);
  arm("p1", { own: ["u"] });
  expect(mayRun("p1", "u", true)).toBe(true);
  // A NEW REVISION: what was asked on the old one asks nothing now.
  sawDone("p1", ["v"]);
  arm("p1", { later: ["v"] });
  onRevision("p1", 2);
  sawDone("p1", []);
  expect(mayRun("p1", "u", true)).toBe(false);
  expect(mayRun("p1", "v", false)).toBe(false);
});

// A MARK SEEN HOLDS THE STEP: once this view saw the engine hold a step for
// the person's press, an answer without the mark lifts nothing; only a press
// on the step itself or Let Ask Crewlet do it again does. Mutation: read the
// hold from the latest answer alone, or let a later ask lift it, and this
// fails.
test("a step this view saw the engine hold waits for a press on it, whatever a later answer says", () => {
  arm("p1", { later: ["u", "w"] });
  sawMarked("p1", ["u", "w"]);
  expect(mayRun("p1", "u", false)).toBe(false);
  arm("p1", { later: ["u"] });
  expect(mayRun("p1", "u", false)).toBe(false);
  arm("p1", { own: ["u"] });
  expect(mayRun("p1", "u", false)).toBe(true);
  proceededOn("p1", 2);
  arm("p1", { later: ["w"] });
  expect(mayRun("p1", "w", false)).toBe(true);
});

// A NEW REVISION IS HEARD AT ONCE: forgetting the asks redraws the card, so a
// Continue the revision calls for shows without waiting for another change.
// Mutation: forget the asks quietly, and this fails.
test("a new revision tells the card to draw again", () => {
  onRevision("p1", 1);
  let heard = 0;
  const off = onRunner(() => heard++);
  const before = runnerVersion();
  onRevision("p1", 2);
  off();
  expect(heard).toBe(1);
  expect(runnerVersion()).toBe(before + 1);
});

// A STEP SEEN MADE CURRENT AGAIN WAITS FOR A PRESS: a step this view saw done
// and sees undone again, which no press here asked for, is held, and one the
// person's own Do it again asked for is not. Mutation: forget what was seen
// done, or hold what a press asked for, and this fails.
test("a step seen done and then undone without a press here waits for one", () => {
  arm("p1", { later: ["a"] });
  sawDone("p1", ["a", "b"]);
  sawDone("p1", ["a"]);
  expect(mayRun("p1", "b", false)).toBe(false);
  arm("p1", { own: ["a"] });
  sawDone("p1", []);
  expect(mayRun("p1", "a", false)).toBe(true);
  arm("p1", { later: ["b"] });
  expect(mayRun("p1", "b", false)).toBe(true);
});

// A KEY SAVED HERE KEEPS ITS STEP THE RUNNER'S until the plan is seen to
// read it done, or the person presses on it; a step made current again after
// that is a new one to work. Mutation: forget the save before the plan read
// it done, or keep it across a done, and this fails.
test("a key saved here is remembered until its step is seen done or pressed on", () => {
  sawDone("p1", []);
  noteSaved("p1", "k");
  sawDone("p1", []);
  expect(savedHere("p1", "k")).toBe(true);
  sawDone("p1", ["k"]);
  expect(savedHere("p1", "k")).toBe(false);
  noteSaved("p1", "k");
  arm("p1", { own: ["k"] });
  expect(savedHere("p1", "k")).toBe(false);
  noteSaved("p1", "k");
  let heard = 0;
  const off = onRunner(() => heard++);
  sawDone("p1", ["k"]);
  off();
  expect(heard).toBe(1);
});

// A WATCHED STEP BACKS OFF: at once, then 10, 15 and 30 seconds, then every
// minute. Mutation: look on a fixed beat, and this fails.
test("a watched step is looked at once, then after 10, 15 and 30 seconds, then every minute", () => {
  expect([0, 1, 2, 3, 4, 5, 9].map(watchDelay)).toEqual([
    0, 10_000, 15_000, 30_000, 60_000, 60_000, 60_000,
  ]);
});
