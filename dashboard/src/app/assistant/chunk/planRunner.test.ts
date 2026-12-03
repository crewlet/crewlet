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

// EVERY STEP IS THE RUNNER'S ON A PLAN LET ASK CREWLET DO (ADR-0186): a vendor
// step in reach is run in the browser until a run did it, then confirmed by
// its check, or for a step Crewlet reads, by reading its agent's identity
// again; a key the app holds is saved, and a key step with none stays the
// runner's until that is final; a change is prepared (a setup form's filled)
// and then waits on its approval; a step in Crewlet that needs choices is
// asked of Ask Crewlet; a step the plan sees done is watched. A run that found
// its step already so finished it, as a done run did.
// Mutation: watch a step with no watch, run again a step found already so,
// hand a step that needs choices back to the person, or run a vendor step
// out of reach, and this fails.
test("the runner works each step, watches it, or says why it waits", () => {
  const outside = step({ kind: "outside", watch: "check", field: "reader" });
  expect(runnerAct(outside, facts({ inReach: true }))).toEqual({ kind: "browser" });
  expect(runnerAct(outside, facts())).toEqual({ kind: "watch", by: "check" });
  const ran = { ...outside, run: { turn_id: "t", outcome: "done" as const, said: "", at: "" } };
  expect(runnerAct(ran, facts({ inReach: true }))).toEqual({ kind: "watch", by: "check" });
  // A STEP CREWLET READS, done in the browser: its identity is read again.
  expect(runnerAct({ ...ran, watch: "read" }, facts({ inReach: true }))).toEqual({
    kind: "confirm",
  });
  // A RUN THAT FOUND THE STEP ALREADY SO finished it as a done run did; one
  // that ended not done leaves it to run again.
  const already = { ...ran, run: { ...ran.run, outcome: "already" as const } };
  expect(runnerAct(already, facts({ inReach: true }))).toEqual({ kind: "watch", by: "check" });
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
  // A STEP READ IN PLACE is watched; ONE THAT NEEDS CHOICES is Ask Crewlet's.
  expect(runnerAct(key, facts())).toEqual({ kind: "watch", by: "read" });
  expect(runnerAct(step({}), facts())).toEqual({ kind: "ask" });

  const change = step({ kind: "change", change: { tool: "t", summary: "s" } });
  expect(runnerAct(change, facts())).toEqual({ kind: "prepare" });
  expect(runnerAct({ ...change, field: "enabled" }, facts({ goal: false }))).toEqual({
    kind: "fill",
  });
  // AN AGENT'S GOAL ON A SETUP PLAN is prepared as a goal's change is.
  expect(runnerAct(change, facts({ goal: false }))).toEqual({ kind: "prepare" });
  const proposed = {
    ...change,
    change: { ...change.change!, proposal_state: "proposed" as const },
  };
  expect(runnerAct(proposed, facts())).toEqual({ kind: "approve" });

  expect(runnerAct(step({ kind: "check", watch: "check" }), facts())).toEqual({
    kind: "watch",
    by: "check",
  });
  expect(runnerAct(step({ kind: "check", watch: "read" }), facts())).toEqual({
    kind: "watch",
    by: "read",
  });
});

/** Every shape of step a plan draws, by its kind, words, check, run and key. */
function everyStep(): AssistantPlanStep[] {
  const kinds: AssistantPlanStep["kind"][] = [
    "first",
    "change",
    "outside",
    "crewlet",
    "hand_off",
    "check",
    "wait",
    "setup",
  ];
  const runs: AssistantPlanStep["run"][] = [
    undefined,
    ...(["done", "already", "not_done"] as const).map((outcome) => ({
      turn_id: "t",
      outcome,
      said: "",
      at: "",
    })),
  ];
  const states = [undefined, "proposed", "approved", "applied", "declined", "failed"] as const;
  const out: AssistantPlanStep[] = [];
  for (const kind of kinds) {
    for (const field of [undefined, "a_field"]) {
      for (const watch of [undefined, "check", "read"] as const) {
        for (const run of runs) {
          for (const proposal_state of kind === "change" ? states : [undefined]) {
            out.push(
              step({
                kind,
                field,
                watch,
                run,
                open: { label: "the page", screen: "integration", href: "#/" },
                ...(kind === "change"
                  ? { change: { tool: "t", summary: "s", proposal_state } }
                  : {}),
              }),
            );
          }
        }
      }
    }
  }
  return out;
}

// NO STEP IS HANDED BACK WITH THE PERSON'S BUTTONS ON A RUNNING PLAN: across
// every kind and shape of step, in reach of the browser or not, with a key
// held or not, the runner works it, watches it, or waits saying why in one
// line, with at most one quiet way out; the person's word ("I've done it") is
// that way out only for a step at a vendor no browser here reaches that
// nothing Crewlet runs can see. Mutation: return nothing for a step in
// Crewlet that needs choices, as the runner did, or offer the person's word
// for a step Crewlet checks, and this fails.
test("no step a running plan reaches is handed back with the person's buttons", () => {
  for (const s of everyStep()) {
    for (const at of [
      facts(),
      facts({ goal: false }),
      facts({ inReach: true }),
      facts({ identity }),
      facts({ identity, held: file("app") }),
    ]) {
      const act = runnerAct(s, at);
      const shape = `${s.kind} field=${s.field} watch=${s.watch} run=${s.run?.outcome} ${JSON.stringify(at)}`;
      expect(act, shape).not.toBeNull();
      if (act.kind === "wait") expect(act.why.length, shape).toBeGreaterThan(0);
      if (act.kind === "wait" && act.way === "done") {
        expect(s.kind === "outside" && !at.inReach && !s.watch && !s.field, shape).toBe(true);
      }
    }
  }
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
