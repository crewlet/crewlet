/**
 * The plan runner's own rules: what it does on each kind of step, its one
 * action a step until a press asks again, and how it backs off a watched step.
 */

import { afterEach, expect, test } from "vitest";
import {
  ASSISTANT_PLAN_CHECK_GAP_MS,
  ASSISTANT_PLAN_WATCH_ASK_AFTER_MS,
  type AssistantPlanCard,
  type AssistantPlanStep,
} from "~/contract/assistant.ts";
import type { HandedFile } from "~/lib/desktop/handoff.ts";
import {
  answeredAfter,
  arm,
  armed,
  checkedHere,
  checkedWithinGap,
  claim,
  claimReread,
  failedOf,
  guideAct,
  holdOf,
  leftAuto,
  mayRun,
  nextSend,
  noteAnswered,
  noteBack,
  noteChecked,
  noteFailed,
  noteOut,
  notePresses,
  noteReread,
  noteSaved,
  noteStopped,
  noteWatching,
  onRevision,
  onRunner,
  outOn,
  proceededOn,
  readHeldOn,
  readRefused,
  readsInPlace,
  readWaitFrom,
  rearm,
  reloadRunnerForTest,
  rereadFailedOf,
  resetRunnerForTest,
  roundOf,
  runnerAct,
  runnerVersion,
  runsAfterCheck,
  savedHere,
  sawAct,
  sawDone,
  sawDrawn,
  sawMarked,
  sawMarkOn,
  sawPresses,
  startsAnswer,
  stoppedOf,
  takeRun,
  takingRun,
  tookRun,
  unclaim,
  watchDelay,
  watchedOut,
  watchedOutAt,
  watchKey,
  type RunnerAct,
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

/** Plan "p" at `version`, as the engine answered it, holding `steps`. */
const answered = (version: number, ...steps: AssistantPlanStep[]): AssistantPlanCard => ({
  plan_id: "p",
  source: "setup",
  title: "A plan",
  from: "",
  revision: 1,
  steps,
  stopped: false,
  version,
});

const facts = (over: Partial<StepFacts> = {}): StepFacts => ({
  goal: true,
  inReach: false,
  held: null,
  identity: null,
  listed: true,
  saved: false,
  watchedOut: false,
  checkedNow: false,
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
  expect(runnerAct(outside, facts({ inReach: true, checkedNow: true }))).toEqual({
    kind: "browser",
  });
  expect(runnerAct(outside, facts())).toEqual({ kind: "watch", by: "check" });
  const ran = {
    ...outside,
    run: { turn_id: "t", outcome: "done" as const, said: "", at: "", attempt: 1 },
  };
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
  expect(runnerAct(undone, facts({ inReach: true, checkedNow: true }))).toEqual({
    kind: "browser",
  });

  const key = step({ watch: "read" });
  expect(runnerAct(key, facts({ held: file("app"), identity }))).toEqual({
    kind: "save_key",
    file: file("app"),
    identity,
  });
  // A FILE FOR AN AGENT'S OWN FORM is the person's to save, beside what else it asks.
  expect(runnerAct(key, facts({ held: file("app") }))).toMatchObject({ kind: "wait", way: "open" });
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

// CHECKED BEFORE ITS RUN (ADR-0186): a vendor step its own check reads is
// checked before its browser run, unless a check read it within the engine's
// gap; one the check reads on its way at the vendor is watched, never run,
// and one it reads done starts nothing. The check and the run it lets start
// are one press's action: the check keeps the press's ask for the run, once,
// and a check that leaves nothing to do spends it. Mutation: start the run
// without the check, run a step on its way, let the check spend the press
// its run needs, or leave a press unspent by a check that ran nothing, and
// this fails.
test("a vendor step its check reads is checked before its browser run", () => {
  const now = Date.parse("2026-12-01T09:00:00Z");
  const outside = step({ kind: "outside", watch: "check" });
  expect(runnerAct(outside, facts({ inReach: true }))).toEqual({ kind: "check" });
  expect(roundOf({ kind: "check" })).toBe("check");
  const read = (outcome: "missing" | "pending", ago: number): AssistantPlanStep => ({
    ...outside,
    state: outcome === "missing" ? "failed" : "checking",
    check: { outcome, said: "", at: new Date(now - ago).toISOString() },
  });
  const missing = read("missing", 2_000);
  expect(checkedWithinGap(missing, now)).toBe(true);
  expect(checkedWithinGap(read("missing", ASSISTANT_PLAN_CHECK_GAP_MS), now)).toBe(false);
  expect(checkedWithinGap(outside, now)).toBe(false);
  expect(runnerAct(missing, facts({ inReach: true, checkedNow: true }))).toEqual({
    kind: "browser",
  });
  expect(runsAfterCheck(missing)).toBe(true);
  // ON ITS WAY AT THE VENDOR, or done: no run follows.
  const pending = read("pending", 2_000);
  expect(runnerAct(pending, facts({ inReach: true, checkedNow: true }))).toEqual({
    kind: "watch",
    by: "check",
  });
  expect(runsAfterCheck(pending)).toBe(false);
  expect(runsAfterCheck({ ...missing, state: "done" })).toBe(false);
  // A STEP NO CHECK READS starts its run at once.
  expect(runnerAct(step({ kind: "outside" }), facts({ inReach: true }))).toEqual({
    kind: "browser",
  });

  // ONE PRESS: on a step held for it, the check keeps its ask for the run.
  arm("p", { own: ["s"], at: 1 });
  expect(claim("p", "s", true, "check")).toBe(true);
  expect(checkedHere("p", "s")).toBe(false);
  noteChecked("p", "s", nextSend(), answered(2, missing));
  expect(checkedHere("p", "s")).toBe(true);
  expect(claim("p", "s", true, "")).toBe(true);
  expect(claim("p", "s", true, "")).toBe(false);
  // A CHECK THAT LEAVES NOTHING TO DO spends the press, and a press asks anew.
  arm("p", { own: ["s"], at: 1 });
  expect(checkedHere("p", "s")).toBe(false);
  expect(claim("p", "s", true, "check")).toBe(true);
  noteChecked("p", "s", nextSend(), answered(3, pending));
  expect(checkedHere("p", "s")).toBe(false);
  expect(mayRun("p", "s", true, "")).toBe(false);
});

// A CHECK BEFORE A RUN LETS IT START UNTIL A PLAN DRAWN LATER HOLDS NO CHECK
// OF THE STEP, which a reopen cleared: through a plan drawn older than the
// answer (still paced) or later still holding a check, and no further than a
// later one holding none, whatever older version a card draws after. An
// answer holding no check (read after the engine's 429 inside its gap, a
// reopen having cleared its reading) lets the run start until a later
// version is drawn; one refused, or cleared by a reopen drawn before it or
// after, spends the press. Mutation: keep the mark, or the press's ask, past
// a later version holding no check, end it at an older one or at one holding
// a check, or mark a check a plan drawn since cleared, and this fails.
test("a check before a run lets it start until a plan drawn later holds no check of the step", () => {
  const bare = step({ kind: "outside", watch: "check" });
  const missing: AssistantPlanStep = {
    ...bare,
    state: "failed",
    check: { outcome: "missing", said: "", at: "2026-12-01T09:00:00Z" },
  };
  const pressed = () => {
    arm("p", { own: ["s"], at: 1 });
    expect(claim("p", "s", true, "check")).toBe(true);
  };
  pressed();
  noteChecked("p", "s", nextSend(), answered(3, missing));
  sawDrawn(answered(2, bare), nextSend());
  expect(checkedHere("p", "s")).toBe(true);
  sawDrawn(answered(4, missing), nextSend());
  expect(checkedHere("p", "s")).toBe(true);
  expect(mayRun("p", "s", true, "")).toBe(true);
  // A REOPEN cleared the check: the press is spent, so the step it holds
  // waits on another, which checks first.
  sawDrawn(answered(5, bare), nextSend());
  expect(checkedHere("p", "s")).toBe(false);
  expect(mayRun("p", "s", true, "")).toBe(false);
  // ANSWERED AT A VERSION A PLAN DRAWN SINCE CLEARS, an older one drawn after.
  pressed();
  sawDrawn(answered(3, missing), nextSend());
  noteChecked("p", "s", nextSend(), answered(4, missing));
  expect(checkedHere("p", "s")).toBe(false);
  expect(mayRun("p", "s", true, "")).toBe(false);
  // NO CHECK OF THE STEP ON THE ANSWER: the run starts, until a later version holds none.
  pressed();
  noteChecked("p", "s", nextSend(), answered(6, bare));
  expect(checkedHere("p", "s")).toBe(true);
  sawDrawn(answered(6, bare), nextSend());
  expect(mayRun("p", "s", true, "")).toBe(true);
  sawDrawn(answered(7, bare), nextSend());
  expect(checkedHere("p", "s")).toBe(false);
  // A CHECK REFUSED spends the press.
  pressed();
  noteChecked("p", "s", nextSend(), null);
  expect(checkedHere("p", "s")).toBe(false);
  expect(mayRun("p", "s", true, "")).toBe(false);
  // ON A LATER VERSION THAT KEEPS IT, it stands.
  pressed();
  noteChecked("p", "s", nextSend(), answered(8, missing));
  expect(checkedHere("p", "s")).toBe(true);
});

// A RUN A PRESS HERE TOOK STAYS ITS STEP'S ACT until the plan drawn can say
// where it stands: through reads drawn while its claim is out, or sent before
// the claim came back, and no longer once a read sent after it is drawn; a
// step no press here took, and a press whose claim was never made, hold
// nothing. Mutation: end it on a read drawn before its claim came back, or
// keep it past one sent after, and this fails.
test("a run a press here took stays its step's act until a read sent after its claim is drawn", () => {
  const press = nextSend();
  takeRun("p", "s", press);
  expect(takingRun("p", "s")).toBe(true);
  sawDrawn(answered(1), nextSend());
  expect(takingRun("p", "s")).toBe(true);
  const before = nextSend();
  tookRun("p", "s", press, nextSend());
  sawDrawn(answered(1), before);
  expect(takingRun("p", "s")).toBe(true);
  sawDrawn(answered(1), nextSend());
  expect(takingRun("p", "s")).toBe(false);
  tookRun("p", "t", nextSend(), nextSend());
  expect(takingRun("p", "t")).toBe(false);
  const again = nextSend();
  takeRun("p", "s", again);
  tookRun("p", "s", again, null);
  expect(takingRun("p", "s")).toBe(false);
});

// A RUN A PRESS HERE TOOK IS THAT PRESS'S: a claim of the run that comes back
// for an earlier press, or for the runner's own act, answered or handed back,
// neither ends nor forgets what a later press took, so a read drawn after it
// leaves the run the step's act until the later press's own claim is back.
// Mutation: let any claim of the step's run end it, and this fails.
test("a run a later press took outlasts an earlier claim of it", () => {
  const first = nextSend();
  takeRun("p", "s", first);
  const runner = nextSend();
  const second = nextSend();
  takeRun("p", "s", second);
  tookRun("p", "s", first, nextSend());
  tookRun("p", "s", runner, nextSend());
  sawDrawn(answered(1), nextSend());
  expect(takingRun("p", "s")).toBe(true);
  tookRun("p", "s", first, null);
  expect(takingRun("p", "s")).toBe(true);
  tookRun("p", "s", second, nextSend());
  sawDrawn(answered(1), nextSend());
  expect(takingRun("p", "s")).toBe(false);
});

// AN ANSWER IS ITS OWN PRESS'S (ADR-0186): the check, or the refusal, of an
// act begun before a newer press asked for its step, made elsewhere and seen
// here, says nothing of that press: it neither lets the run start nor spends
// the press, nor is its refusal kept; the act's answers of a press made here,
// from where the press began, count. Mutation: weigh an answer by when it
// came back, or place a press's ask after the act it begins, and this fails.
test("an answer to an act begun before a newer press says nothing of that press", () => {
  const missing = step({
    kind: "outside",
    watch: "check",
    state: "failed",
    check: { outcome: "missing", said: "", at: "2026-12-01T09:00:00Z" },
  });
  const noCheck = "This node cannot record a check now.";
  arm("p", { own: ["s"], at: 1 });
  expect(claim("p", "s", true, "check")).toBe(true);
  const earlier = nextSend();
  // A PRESS MADE ELSEWHERE, seen while that check is out.
  sawPresses("p", new Map([["s", 0]]));
  sawPresses("p", new Map([["s", 1]]));
  noteChecked("p", "s", earlier, null);
  noteFailed("p", "s", "check", earlier, noCheck);
  expect(failedOf("p", "s", "check")).toBeUndefined();
  expect(claim("p", "s", true, "check")).toBe(true);
  noteChecked("p", "s", earlier, answered(2, missing));
  expect(checkedHere("p", "s")).toBe(false);
  // A PRESS HERE, from where it began.
  const pressed = nextSend();
  arm("p", { own: ["s"], at: 1 }, pressed);
  expect(claim("p", "s", true, "check")).toBe(true);
  noteFailed("p", "s", "check", pressed, noCheck);
  expect(failedOf("p", "s", "check")).toBe(noCheck);
  noteChecked("p", "s", pressed, answered(3, missing));
  expect(checkedHere("p", "s")).toBe(true);
});

// A PRESS'S OWN ACT'S REFUSAL STANDS, WHICHEVER CAME BACK FIRST: the app's
// question, asked at the press itself and refused before the engine took the
// press, outlasts the press's ask and its act's claim, both placed where the
// press began, while an earlier act's refusal goes. Mutation: forget every
// refusal of the step at a press or a claim, and this fails.
test("a press keeps its own act's refusal that came back before the engine took it", () => {
  const [check, run] = ["check", ""];
  const [noCheck, declined] = ["This node cannot record a check now.", "You declined it."];
  noteFailed("p", "s", check, nextSend(), noCheck);
  const pressed = nextSend();
  noteFailed("p", "s", run, pressed, declined);
  arm("p", { own: ["s"], at: 1 }, pressed);
  expect(failedOf("p", "s", check)).toBeUndefined();
  expect(failedOf("p", "s", run)).toBe(declined);
  expect(claim("p", "s", false, run, false, pressed)).toBe(true);
  expect(failedOf("p", "s", run)).toBe(declined);
});

// ONE PRESS AT A TIME: a step's act is out from when it sends its claim, or
// the check before its run, until that comes back, with the press that
// began it, "" for the runner's own; an earlier act's coming back leaves a
// later one's out. Mutation: end an act's out at another's answer.
test("a step's act is out until what it sent comes back, a later act's outlasting an earlier's", () => {
  expect(outOn("p", "s")).toBeUndefined();
  const runner = nextSend();
  noteOut("p", "s", runner);
  expect(outOn("p", "s")).toEqual({ began: runner, press: "" });
  const press = nextSend();
  noteOut("p", "s", press, "Try again");
  noteBack("p", "s", runner);
  expect(outOn("p", "s")).toEqual({ began: press, press: "Try again" });
  noteBack("p", "s", press);
  expect(outOn("p", "s")).toBeUndefined();
});

// A PRESS SEEN WHILE AN ACT IS OUT IS WEIGHED BY THAT ACT'S ANSWERS
// (ADR-0186): a count risen on the step while its act is out asks for
// nothing yet. An answer to the act that counts it (the act's own press,
// applied before its answer came back, or one the act came after) leaves the
// act the press's, its refusal kept; a rise no answer to the act counts is a
// newer press, asked for afresh once the act is back. Mutation: follow a
// rise seen while an act is out at once, or drop one no answer counted.
test("a press count seen risen while an act is out waits for that act's answers", () => {
  const declined = "You declined it.";
  sawPresses("p", new Map([["s", 0]]));
  // THE PRESS HERE, its question refused, then a read counting it drawn first.
  const pressed = nextSend();
  noteOut("p", "s", pressed, "Try again");
  noteFailed("p", "s", "", pressed, declined);
  sawPresses("p", new Map([["s", 1]]));
  expect(failedOf("p", "s", "")).toBe(declined);
  notePresses("p", "s", 1);
  arm("p", { own: ["s"], at: 1 }, pressed);
  expect(claim("p", "s", false, "", false, pressed)).toBe(true);
  noteBack("p", "s", pressed);
  expect(failedOf("p", "s", "")).toBe(declined);
  expect(mayRun("p", "s", false, "")).toBe(false);
  // A PRESS MADE AFTER THE NEXT ACT: the act's answer does not count it.
  const after = nextSend();
  noteOut("p", "s", after);
  sawPresses("p", new Map([["s", 2]]));
  notePresses("p", "s", 1);
  expect(mayRun("p", "s", false, "")).toBe(false);
  noteBack("p", "s", after);
  expect(mayRun("p", "s", false, "")).toBe(true);
  expect(failedOf("p", "s", "")).toBeUndefined();
});

// A PRESS AN ANSWER COUNTS LIFTS A HOLD DRAWN BEFORE IT (ADR-0186): the
// engine lifts a step's hold at each press on it, so a press that an answer
// to this view's act counts, made since every hold of the step this view saw,
// lifted them; where the act has still to take what answers it (the run its
// check lets start), that press asks for it, a step a revision changed
// included, and a hold that counts the press came after it, and stands.
// Mutation: lift no mark at a press an answer counts, give it no ask for the
// act still to take, or lift a hold that counts it.
test("a press an answer counts lifts a hold drawn before it, never one drawn after", () => {
  rearm("p");
  sawPresses("p", new Map([["s", 0]]));
  sawMarked("p", new Map([["s", 0]]), 2);
  expect(mayRun("p", "s", false)).toBe(false);
  // A PRESS MADE ELSEWHERE SINCE, counted by the answer to an act under way.
  notePresses("p", "s", 1);
  expect(sawMarkOn("p", "s")).toBe(false);
  expect(mayRun("p", "s", false)).toBe(true);
  expect(mayRun("p", "s", true)).toBe(false);
  // HELD AGAIN, and a press since counted by a check's answer, its run still to take.
  sawMarked("p", new Map([["s", 1]]), 4);
  notePresses("p", "s", 2, true);
  expect(sawMarkOn("p", "s")).toBe(false);
  expect(mayRun("p", "s", true)).toBe(true);
  // A HOLD COUNTING THAT PRESS came after it: an answer counting it lifts nothing.
  sawMarked("p", new Map([["s", 2]]), 6);
  notePresses("p", "s", 2, true);
  expect(sawMarkOn("p", "s")).toBe(true);
  expect(mayRun("p", "s", false)).toBe(false);
  expect(mayRun("p", "s", true)).toBe(false);
});

// AN ACT HANDED BACK UNSTARTED RUNS AGAIN FOR THE PRESS THAT ASKED FOR IT
// (ADR-0186), a step a revision changed included, unless a hold drawn since
// spent that press, or a new revision forgot it. Mutation: hand back only the
// act, give back a press a hold spent, or one asked on an earlier revision.
test("an act handed back unstarted runs again for the press that asked for it", () => {
  rearm("p");
  onRevision("p", 2);
  arm("p", { own: ["s"], at: 3 });
  expect(claim("p", "s", true)).toBe(true);
  expect(mayRun("p", "s", true)).toBe(false);
  unclaim("p", "s", "");
  expect(mayRun("p", "s", true)).toBe(true);
  // A HOLD DRAWN SINCE THE PRESS spends it: the act handed back waits for another.
  expect(claim("p", "s", true)).toBe(true);
  sawMarked("p", new Map([["s", 1]]), 4);
  unclaim("p", "s", "");
  expect(mayRun("p", "s", true)).toBe(false);
  // A NEW REVISION forgets the press an act took.
  arm("p", { own: ["s"], at: 5 });
  expect(claim("p", "s", true)).toBe(true);
  onRevision("p", 3);
  unclaim("p", "s", "");
  expect(mayRun("p", "s", true)).toBe(false);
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
      attempt: 1,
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
      facts({ watchedOut: true }),
      facts({ inReach: true, watchedOut: true }),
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
  noteFailed("p1", "t", "", nextSend(), "You did not confirm it’s you, so the key was not saved.");
  arm("p1", { own: ["t"], at: 1 });
  expect(failedOf("p1", "t", "")).toBeUndefined();
  expect(claim("p1", "t", false)).toBe(true);
  // A STEP THAT RAN BEFORE, made current again by anything but a press for it.
  expect(claim("p1", "s", false)).toBe(false);
  arm("p1", { own: ["s"], later: ["t"], at: 1 });
  expect(claim("p1", "s", false)).toBe(true);
  expect(claim("p1", "t", false)).toBe(true);
  expect(claim("p2", "s", false)).toBe(false);
});

// A READ THE ENGINE REFUSED WITH NO WAIT HOLDS ITS STEP'S WATCH UNTIL THE
// ENGINE ANSWERS A REQUEST SENT AFTER IT, WEIGHED BY WHEN IT WAS SENT: an
// answer to a request sent after it lifts the hold and its words, one sent
// before it does not; a refusal of a read sent before an answer already
// taken, or before the hold's own, is stale; a refusal naming a wait lifts
// the hold; other words on the step, and a press asking for it or its claim
// taking them back, leave the hold and its words standing, which only a new
// page view forgets; and the send order is the page view's, whatever card
// sent. Mutation: lift on any answer, hold on a stale refusal, or lift the
// hold with other words, a press or a claim, and this fails.
test("a read refused with no wait holds its step's watch until a read sent after it is answered", () => {
  const [first, second, third, fourth] = [nextSend(), nextSend(), nextSend(), nextSend()];
  expect(first < second && second < third && third < fourth).toBe(true);
  readRefused("p1", "s", third, { said: "This node cannot read the plan now." });
  expect(readHeldOn("p1", "s")).toBe(true);
  expect(holdOf("p1", "s")).toBe("This node cannot read the plan now.");
  noteAnswered("p1", first);
  expect(readHeldOn("p1", "s")).toBe(true);
  expect(answeredAfter("p1", first)).toBe(false);
  // A REFUSAL OF A READ SENT BEFORE THE HOLD'S takes nothing from it.
  readRefused("p1", "s", second, { said: "Older words." });
  readRefused("p1", "s", second, { due: 5_000 });
  expect(readHeldOn("p1", "s")).toBe(true);
  expect(holdOf("p1", "s")).toBe("This node cannot read the plan now.");
  noteAnswered("p1", fourth);
  expect(readHeldOn("p1", "s")).toBe(false);
  expect(holdOf("p1", "s")).toBeUndefined();
  expect(answeredAfter("p1", third)).toBe(true);
  // STALE: sent before the answer already taken.
  readRefused("p1", "s", third, { said: "Stale words." });
  expect(readHeldOn("p1", "s")).toBe(false);
  expect(holdOf("p1", "s")).toBeUndefined();
  // A WAIT NAMED lifts a hold, and holds nothing where none stood.
  readRefused("p1", "s", nextSend(), { said: "Held." });
  readRefused("p1", "s", nextSend(), { due: 5_000 });
  expect(readHeldOn("p1", "s")).toBe(false);
  expect(holdOf("p1", "s")).toBeUndefined();
  noteFailed("p1", "s", "", nextSend(), "An act's words.");
  readRefused("p1", "s", nextSend(), { due: 5_000 });
  expect(failedOf("p1", "s", "")).toBe("An act's words.");
  expect(readHeldOn("p1", "s")).toBe(false);
  // OTHER WORDS, AND A PRESS OR A CLAIM TAKING THEM BACK, leave the hold;
  // a new page view forgets it.
  readRefused("p1", "s", nextSend(), { said: "Held." });
  noteFailed("p1", "s", "", nextSend(), "Other words.");
  noteReread("p1", "s", "The vendor's words.");
  expect(readHeldOn("p1", "s")).toBe(true);
  expect(holdOf("p1", "s")).toBe("Held.");
  arm("p1", { own: ["s"], at: 1 });
  expect(failedOf("p1", "s", "")).toBeUndefined();
  expect(rereadFailedOf("p1", "s")).toBeUndefined();
  expect(holdOf("p1", "s")).toBe("Held.");
  noteFailed("p1", "s", "", nextSend(), "Other words.");
  noteReread("p1", "s", "The vendor's words.");
  expect(claim("p1", "s", false)).toBe(true);
  expect(failedOf("p1", "s", "")).toBeUndefined();
  expect(rereadFailedOf("p1", "s")).toBeUndefined();
  expect(readHeldOn("p1", "s")).toBe(true);
  expect(holdOf("p1", "s")).toBe("Held.");
  resetRunnerForTest();
  expect(readHeldOn("p1", "s")).toBe(false);
  expect(holdOf("p1", "s")).toBeUndefined();
});

// A REFUSAL SAYS WHETHER IT COUNTS, by when its read was sent, whichever came
// back first, so the wait it names times the watch's next look only where it
// does: one of a read sent after the latest answer and after the step's
// newest refusal counts, holding or naming a wait alike, where nothing was
// held too; one sent before either is stale, a counted refusal naming a wait
// included, and holds nothing and times nothing. Mutation: count a stale
// refusal, keep no place for a counted one naming a wait, or count not one
// naming a wait where nothing was held, and this fails.
test.each([
  {
    read: "sent after the latest answer, with no wait",
    before: "answer",
    refused: { said: "Held." },
    counts: true,
  },
  { read: "naming a wait, nothing held", before: null, refused: { due: 5_000 }, counts: true },
  {
    read: "sent before the latest answer",
    before: "answer",
    refused: { due: 5_000 },
    counts: false,
  },
  { read: "sent before the hold's own", before: "hold", refused: { due: 5_000 }, counts: false },
  {
    read: "sent before a counted refusal naming a wait, with no wait",
    before: "wait",
    refused: { said: "Older words." },
    counts: false,
  },
  {
    read: "sent before a counted refusal naming a wait, naming its own",
    before: "wait",
    refused: { due: 20_000 },
    counts: false,
  },
] as const)("a refusal of a read $read counts: $counts", ({ before, refused, counts }) => {
  const early = nextSend();
  if (before === "answer") noteAnswered("p1", nextSend());
  if (before === "hold") readRefused("p1", "s", nextSend(), { said: "The hold's words." });
  const waited = nextSend();
  if (before === "wait") expect(readRefused("p1", "s", waited, { due: 2_000 })).toBe(true);
  const at = counts ? nextSend() : early;
  expect(readRefused("p1", "s", at, refused)).toBe(counts);
  expect(holdOf("p1", "s")).toBe(
    counts && "said" in refused
      ? refused.said
      : !counts && before === "hold"
        ? "The hold's words."
        : undefined,
  );
  // THE WAIT THAT TIMES A LOOK sent at the first place is the newest one standing.
  expect(readWaitFrom("p1", "s", early)).toBe(
    counts && "due" in refused ? refused.due : before === "wait" ? 2_000 : undefined,
  );
});

// A WAIT TIMES ONLY A LOOK WHOSE READ WENT OUT WITH ITS OWN OR BEFORE IT: a
// look whose read went out after is the later word, and an answer to a read
// sent after the refusal takes the wait away, while one to a read sent before
// it does not. Mutation: time a look by any wait standing, or let an older
// answer take it away or a later one keep it, and this fails.
test("a wait times a look sent with its read or before it, until a later read is answered", () => {
  const [look, refused, later] = [nextSend(), nextSend(), nextSend()];
  readRefused("p1", "s", refused, { due: 30_000 });
  expect(readWaitFrom("p1", "s", look)).toBe(30_000);
  expect(readWaitFrom("p1", "s", refused)).toBe(30_000);
  expect(readWaitFrom("p1", "s", later)).toBeUndefined();
  noteAnswered("p1", look);
  expect(readWaitFrom("p1", "s", look)).toBe(30_000);
  noteAnswered("p1", later);
  expect(readWaitFrom("p1", "s", look)).toBeUndefined();
});

// A STEP'S WORDS ARE KEPT BY WHO WROTE THEM: only its act's refusal is one a
// press tries again ([failedOf]), never a hold on its watch's reads nor its
// agent's re-read at the vendor; the re-read's refusal neither lifts a hold
// nor takes its words, and its answer takes back only its own words, while
// an answer of the engine's lifts the hold and leaves the re-read's.
// Mutation: count a hold's or a re-read's words as the act's refusal, lift
// the hold at the re-read's refusal, or clear another's words at its answer,
// and this fails.
test("only an act's own words are its refusal, and a vendor re-read's never take a hold", () => {
  noteFailed("p1", "s", "", nextSend(), "An act's words.");
  expect(failedOf("p1", "s", "")).toBe("An act's words.");
  noteFailed("p1", "s", "", nextSend(), null);
  noteReread("p1", "s", "Something in front of the engine answered 409.");
  expect(rereadFailedOf("p1", "s")).toBe("Something in front of the engine answered 409.");
  expect(failedOf("p1", "s", "")).toBeUndefined();
  expect(readHeldOn("p1", "s")).toBe(false);
  noteAnswered("p1", nextSend());
  expect(rereadFailedOf("p1", "s")).toBe("Something in front of the engine answered 409.");
  noteReread("p1", "s", null);
  expect(rereadFailedOf("p1", "s")).toBeUndefined();
  // A HOLD STANDS through the re-read's refusal and its answer alike.
  readRefused("p1", "s", nextSend(), { said: "This node cannot read the plan now." });
  expect(failedOf("p1", "s", "")).toBeUndefined();
  noteReread("p1", "s", "No answer came back from the engine.");
  expect(readHeldOn("p1", "s")).toBe(true);
  expect(holdOf("p1", "s")).toBe("This node cannot read the plan now.");
  expect(rereadFailedOf("p1", "s")).toBe("No answer came back from the engine.");
  expect(failedOf("p1", "s", "")).toBeUndefined();
  noteReread("p1", "s", null);
  expect(readHeldOn("p1", "s")).toBe(true);
  expect(holdOf("p1", "s")).toBe("This node cannot read the plan now.");
  noteFailed("p1", "s", "", nextSend(), "An act's words.");
  noteReread("p1", "s", null);
  expect(failedOf("p1", "s", "")).toBe("An act's words.");
  expect(holdOf("p1", "s")).toBe("This node cannot read the plan now.");
});

// AN ACT'S REFUSAL IS READ FOR THAT ACT ALONE, AND GOES ONCE THE STEP'S ACT
// MOVES ON: a check's refusal is never another act's of the same step; the
// plan drawn giving the step another act, or none, or another step, drops it,
// and the step's act coming back finds none; a refusal of an act a press ran
// ahead of the plan drawn stands until the plan draws it; and a press or a
// claim takes back every round's. Mutation: read a refusal by its step alone,
// or keep one past the step's act moving on, and this fails.
test("an act's refusal is read for its own act alone, and goes once the step's act moves on", () => {
  const [check, browser] = ["check", "browser\u0000"];
  noteFailed("p1", "s", check, nextSend(), "This node cannot record a check now.");
  expect(failedOf("p1", "s", check)).toBe("This node cannot record a check now.");
  expect(failedOf("p1", "s", browser)).toBeUndefined();
  sawAct("p1", "s", check);
  expect(failedOf("p1", "s", check)).toBe("This node cannot record a check now.");
  // A WATCH, NO ONE-SHOT: the check's words go, and stay gone as it comes back.
  sawAct("p1", "s", null);
  expect(failedOf("p1", "s", check)).toBeUndefined();
  sawAct("p1", "s", check);
  expect(failedOf("p1", "s", check)).toBeUndefined();
  // AN ACT A PRESS RAN AHEAD of the plan drawn, refused: said once it is drawn.
  noteFailed("p1", "s", browser, nextSend(), "You did not let Crewlet work in your browser.");
  expect(failedOf("p1", "s", browser)).toBe("You did not let Crewlet work in your browser.");
  sawAct("p1", "s", browser);
  expect(failedOf("p1", "s", browser)).toBe("You did not let Crewlet work in your browser.");
  // ANOTHER STEP UNDER WAY, or none: the first step's goes.
  sawAct("p1", "t", "fill\u0000");
  expect(failedOf("p1", "s", browser)).toBeUndefined();
  noteFailed("p1", "t", "fill\u0000", nextSend(), "Ask Crewlet is busy.");
  sawAct("p1", null, null);
  expect(failedOf("p1", "t", "fill\u0000")).toBeUndefined();
  // A PRESS, OR A CLAIM, takes back every round's words.
  noteFailed("p1", "t", "fill\u0000", nextSend(), "Ask Crewlet is busy.");
  noteFailed("p1", "t", "prepare\u0000", nextSend(), "Ask Crewlet is busy.");
  arm("p1", { own: ["t"], at: 1 });
  expect(failedOf("p1", "t", "fill\u0000")).toBeUndefined();
  expect(failedOf("p1", "t", "prepare\u0000")).toBeUndefined();
  noteFailed("p1", "t", "fill\u0000", nextSend(), "Ask Crewlet is busy.");
  noteFailed("p1", "t", "prepare\u0000", nextSend(), "Ask Crewlet is busy.");
  expect(claim("p1", "t", false, "fill\u0000")).toBe(true);
  expect(failedOf("p1", "t", "fill\u0000")).toBeUndefined();
  expect(failedOf("p1", "t", "prepare\u0000")).toBeUndefined();
});

// AN ACT'S REFUSAL IS WEIGHED BY WHEN THE ACT BEGAN, WHENEVER IT COMES BACK:
// one of an act the plan as drawn has moved on from since, away and back or
// to another act, is not kept, nor said once the step's act comes back; one
// of the act drawn all along is kept; and one of an act a press ran ahead of
// the plan drawn is kept as the plan then draws it, and not once the plan
// drew another first. Mutation: keep a refusal whenever it comes back, weigh
// it by when it came back or by the last move alone, or drop one a press ran
// ahead of the plan, and this fails.
test("an act's refusal that comes back after its step's act moved on is not kept", () => {
  const [check, browser, missing] = ["check", "browser\u0000t1", "missing\u0000t1"];
  const [noCheck, declined] = ["This node cannot record a check now.", "You declined it."];
  rearm("p1");
  sawAct("p1", "s", check);
  // AWAY AND BACK before the refusal came back.
  const checked = nextSend();
  sawAct("p1", "s", null);
  sawAct("p1", "s", check);
  noteFailed("p1", "s", check, checked, noCheck);
  expect(failedOf("p1", "s", check)).toBeUndefined();
  // MOVED ON to another act: not kept, nor said once the act comes back.
  const again = nextSend();
  sawAct("p1", "s", null);
  noteFailed("p1", "s", check, again, noCheck);
  sawAct("p1", "s", check);
  expect(failedOf("p1", "s", check)).toBeUndefined();
  // THE ACT DRAWN ALL ALONG.
  noteFailed("p1", "s", check, nextSend(), noCheck);
  expect(failedOf("p1", "s", check)).toBe(noCheck);
  // A PRESS RAN AHEAD of the plan drawn: kept as the plan draws its act...
  sawAct("p1", "s", missing);
  const pressed = nextSend();
  sawAct("p1", "s", browser);
  noteFailed("p1", "s", browser, pressed, declined);
  expect(failedOf("p1", "s", browser)).toBe(declined);
  // ...and not once the plan drew another first.
  sawAct("p1", "s", missing);
  const ahead = nextSend();
  sawAct("p1", "s", null);
  noteFailed("p1", "s", browser, ahead, declined);
  sawAct("p1", "s", browser);
  expect(failedOf("p1", "s", browser)).toBeUndefined();
});

// A CHECK THE ENGINE REFUSED, WHICH ENDED A STEP'S WATCH, IS THE WATCH'S OWN
// WORDS: never the act's refusal a press tries again, and standing until a
// look is made again, whatever press or claim takes the act's words back.
// Mutation: write it as the act's refusal, or take it back at a press or a
// claim, and this fails.
test("a check that ended a watch is no refusal of the act, and stands until a look", () => {
  const watch = watchKey(step({}));
  noteStopped("p1", watch, "This node cannot record a check now.");
  expect(stoppedOf("p1", watch)).toBe("This node cannot record a check now.");
  expect(failedOf("p1", "s", "")).toBeUndefined();
  noteFailed("p1", "s", "", nextSend(), "An act's words.");
  arm("p1", { own: ["s"], at: 1 });
  expect(failedOf("p1", "s", "")).toBeUndefined();
  expect(claim("p1", "s", false)).toBe(true);
  expect(stoppedOf("p1", watch)).toBe("This node cannot record a check now.");
  noteStopped("p1", watch, null);
  expect(stoppedOf("p1", watch)).toBeUndefined();
});

// A CHECK THAT ENDED A WATCH ENDS THAT WATCH ALONE, UNTIL ITS STEP IS SEEN
// DONE: a watch of the step's next run is a watch it never ended, and a step
// seen done is a new step to work once it is current again. Mutation: keep a
// watch's end by its step, or past its step seen done, and this fails.
test("a check that ended a watch ends that watch alone, until its step is seen done", () => {
  const ran = (turn: string) =>
    step({ run: { turn_id: turn, outcome: "done", said: "Invited.", at: "", attempt: 1 } });
  const words = "This node cannot record a check now.";
  noteStopped("p1", watchKey(ran("run-1")), words);
  expect(stoppedOf("p1", watchKey(ran("run-2")))).toBeUndefined();
  sawDone("p1", ["other"]);
  expect(stoppedOf("p1", watchKey(ran("run-1")))).toBe(words);
  sawDone("p1", ["other", "s"]);
  expect(stoppedOf("p1", watchKey(ran("run-1")))).toBeUndefined();
});

// ONE NOTION OF A WATCH THAT READS THE PLAN IN PLACE decides which steps a
// read's hold falls on and what such a step draws: a saved key, an agent's
// own account, a step the plan reads (asked about or not), and a step that
// waits and is read again; never a check, a one-shot act or a step that waits
// with nothing reading it. Mutation: leave out any one, and this fails.
test("a watch reads the plan in place for exactly the acts that read it", () => {
  const cases: [RunnerAct, boolean][] = [
    [{ kind: "key_wait", identity, saved: true }, true],
    [{ kind: "key_wait", identity, saved: false }, false],
    [{ kind: "confirm" }, true],
    [{ kind: "watch", by: "read" }, true],
    [{ kind: "watch", by: "check" }, false],
    [{ kind: "ask", about: "unconfirmed", by: "read" }, true],
    [{ kind: "ask", about: "missing", by: "check" }, false],
    [{ kind: "ask" }, false],
    [{ kind: "wait", why: "Its approved change is being applied.", reread: true }, true],
    [{ kind: "wait", why: "A field.", way: "show_field", reread: true }, true],
    [{ kind: "wait", why: "By hand.", way: "done" }, false],
    [{ kind: "browser" }, false],
    [{ kind: "check" }, false],
    [{ kind: "save_key", file: file("app"), identity }, false],
    [{ kind: "prepare" }, false],
    [{ kind: "fill" }, false],
    [{ kind: "approve" }, false],
    [{ kind: "key_missing", identity }, false],
  ];
  for (const [act, reads] of cases) expect(readsInPlace(act), JSON.stringify(act)).toBe(reads);
});

// A PLAN THAT LEFT LET ASK CREWLET DO IT FORGETS THE PRESS: once this view
// sees it walked through or stopped, a press made here before saves no key on
// a later choice of it made elsewhere, until a press here since; the engine's
// record still arms the rest. Mutation: keep the press, and this fails.
test("a press made before the plan left Let Ask Crewlet do it saves no key after", () => {
  arm("p1", { later: ["k"] });
  expect(mayRun("p1", "k", false, "", true)).toBe(true);
  leftAuto("p1");
  expect(armed("p1")).toBe(false);
  expect(mayRun("p1", "k", false, "", true)).toBe(false);
  rearm("p1");
  expect(mayRun("p1", "k", false, "", true)).toBe(false);
  expect(mayRun("p1", "k", false)).toBe(true);
  arm("p1", { own: ["k"], at: 1 });
  expect(mayRun("p1", "k", false, "", true)).toBe(true);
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
  arm("p1", { own: ["u"], at: 1 });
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
  sawMarked(
    "p1",
    new Map([
      ["u", 0],
      ["w", 0],
    ]),
    1,
  );
  expect(mayRun("p1", "u", false)).toBe(false);
  arm("p1", { later: ["u"] });
  expect(mayRun("p1", "u", false)).toBe(false);
  arm("p1", { own: ["u"], at: 2 });
  expect(mayRun("p1", "u", false)).toBe(true);
  proceededOn("p1", 2);
  arm("p1", { later: ["w"] });
  expect(mayRun("p1", "w", false)).toBe(true);
});

// A STEP HELD AGAIN AFTER A PRESS ON IT WAITS FOR ANOTHER: the engine lifts a
// step's hold at each press on it, so a hold drawn at a later version than
// this view's press was answered at, or counting a press made elsewhere,
// came after that press (Ask Crewlet's reopen), whichever was seen first; a
// hold from before the press lifts nothing it asked. Mutation: let a press
// the hold outlived lift it, or spend one newer, and this fails.
test("a step held again after a press on it waits for another, whichever was seen first", () => {
  const held = (step: string, presses: number) => new Map([[step, presses]]);
  // THIS VIEW'S PRESS, answered at version 3: a hold from before it lifts nothing.
  arm("p1", { own: ["s"], at: 3 });
  sawMarked("p1", held("s", 1), 2);
  expect(mayRun("p1", "s", true)).toBe(true);
  sawMarked("p1", held("s", 2), 4);
  expect(mayRun("p1", "s", true)).toBe(false);
  expect(sawMarkOn("p1", "s")).toBe(true);
  arm("p1", { own: ["s"], at: 5 });
  expect(mayRun("p1", "s", true)).toBe(true);
  // A PRESS MADE ELSEWHERE first seen in the read that holds the step.
  sawPresses("p1", new Map([["t", 0]]));
  sawMarked("p1", held("t", 1), 6);
  sawPresses("p1", new Map([["t", 1]]));
  expect(mayRun("p1", "t", true)).toBe(false);
  // ONE SEEN BEFORE THE HOLD, held by a later read that counts it.
  sawPresses("p1", new Map([["t", 2]]));
  expect(mayRun("p1", "t", true)).toBe(true);
  sawMarked("p1", held("t", 2), 7);
  expect(mayRun("p1", "t", true)).toBe(false);
  // ONE THE HOLD DRAWN DOES NOT COUNT (an older card's) is newer.
  sawPresses("p1", new Map([["t", 3]]));
  sawMarked("p1", held("t", 2), 6);
  expect(mayRun("p1", "t", true)).toBe(true);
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
  arm("p1", { own: ["a"], at: 1 });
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
  arm("p1", { own: ["k"], at: 1 });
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

const RAN_AT = "2026-01-02T10:05:00Z";

/** A step at the vendor its browser run did at RAN_AT, the run's `attempt`, checked `outcome` at `at`. */
const ranThen = (
  over: Partial<AssistantPlanStep>,
  attempt: number,
  outcome?: "missing" | "pending" | "done",
  at = "2026-01-02T10:06:00Z",
): AssistantPlanStep =>
  step({
    kind: "outside",
    watch: "check",
    field: "reader",
    state: outcome === "missing" ? "failed" : "checking",
    run: { turn_id: `run-${attempt}`, outcome: "done", said: "Invited.", at: RAN_AT, attempt },
    ...(outcome ? { check: { outcome, said: "Read since.", at } } : {}),
    ...over,
  });

// A RUN A CHECK SINCE REFUTED RUNS ONCE MORE BY ITSELF, THEN IS ASKED ABOUT
// (ADR-0186): a finished run stands while no check after it reads the step
// missing (none since, one from before it, one still pending), so an identity
// present or on its way is never invited twice; one a check refuted is run
// again in the browser after that run, once, and then, or where no browser
// here reaches it, Ask Crewlet asks the person how to go on, the step still
// watched; a press since the run is a run, which only a view the browser
// reaches takes. Walked through, it is the person's own again. Mutation: run a
// standing step again, run a refuted one more than once by itself, ask
// without watching on, or ask in a run's place after a press, and this fails.
test("a run a check since refuted runs once more by itself, then is asked about", () => {
  const at = facts({ inReach: true, goal: false });
  expect(runnerAct(ranThen({}, 1), at)).toEqual({ kind: "watch", by: "check" });
  expect(runnerAct(ranThen({}, 1, "missing", "2026-01-02T10:04:00Z"), at)).toEqual({
    kind: "watch",
    by: "check",
  });
  expect(runnerAct(ranThen({}, 1, "pending"), at)).toEqual({ kind: "watch", by: "check" });
  expect(runnerAct(ranThen({}, 1, "missing"), at)).toEqual({ kind: "browser", again: "run-1" });
  expect(runnerAct(ranThen({}, 2, "missing"), at)).toEqual({
    kind: "ask",
    about: "missing",
    after: "run-2",
    by: "check",
  });
  expect(runnerAct(ranThen({}, 1, "missing"), facts({ goal: false }))).toEqual({
    kind: "ask",
    about: "missing",
    after: "run-1",
    by: "check",
  });
  // A PRESS SINCE THE RUN ASKED FOR A RUN: a view the browser reaches runs
  // it, and one it does not waits for that view, never asking in its place.
  const pressed = ranThen({ presses: 1 }, 2, "missing");
  expect(runnerAct(pressed, at)).toEqual({ kind: "browser", again: "run-2" });
  expect(runnerAct(pressed, facts({ goal: false }))).toMatchObject({ kind: "wait", reread: true });
  // AN AGENT'S OWN ACCOUNT, which Crewlet reads: the same rule, by its read.
  const invite = { watch: "read" as const, field: undefined };
  expect(runnerAct(ranThen(invite, 1), at)).toEqual({ kind: "confirm" });
  expect(runnerAct(ranThen(invite, 1, "missing"), at)).toEqual({ kind: "browser", again: "run-1" });
  expect(runnerAct(ranThen(invite, 2, "missing"), at)).toEqual({
    kind: "ask",
    about: "missing",
    after: "run-2",
    by: "read",
  });
  expect(guideAct(ranThen({}, 1))).toEqual({ kind: "watch", by: "check" });
  expect(guideAct(ranThen({}, 1, "missing"))).toBeNull();
});

// EVERY WATCH HAS AN EXIT: a step the runner watched past the window with
// nothing confirming it (a run's step, a step its own check decides, a change
// applied but not read done) is asked about once, after the run or change it
// follows, and still watched by what watched it. Mutation: watch forever, or
// stop watching once asked, and this fails.
test("a step no check confirms within the window is asked about, and still watched", () => {
  const out = facts({ inReach: true, goal: false, watchedOut: true });
  expect(runnerAct(ranThen({}, 1), out)).toEqual({
    kind: "ask",
    about: "unconfirmed",
    after: "run-1",
    by: "check",
  });
  expect(runnerAct(ranThen({ watch: "read", field: undefined }, 1), out)).toEqual({
    kind: "ask",
    about: "unconfirmed",
    after: "run-1",
    by: "read",
  });
  const applied = step({
    kind: "change",
    change: { tool: "t", summary: "s", proposal_id: "p-1", proposal_state: "applied" },
  });
  expect(runnerAct(applied, facts())).toEqual({ kind: "watch", by: "read" });
  expect(runnerAct(applied, out)).toEqual({
    kind: "ask",
    about: "unconfirmed",
    after: "p-1",
    by: "read",
  });
  expect(runnerAct(step({ kind: "check", watch: "check" }), out)).toEqual({
    kind: "ask",
    about: "unconfirmed",
    after: "",
    by: "check",
  });
});

// A WATCH IS TIMED FROM ITS FIRST LOOK, per the run or change it follows: a
// later look never restarts it, and a new run is a new watch. Mutation: time
// from the latest look, or key the watch by the step alone, and this fails.
test("a watch is timed from its first look, per run", () => {
  const first = ranThen({}, 1);
  noteWatching("p1", watchKey(first), 1_000);
  noteWatching("p1", watchKey(first), 500_000);
  expect(watchedOut("p1", watchKey(first), 1_000 + ASSISTANT_PLAN_WATCH_ASK_AFTER_MS - 1)).toBe(
    false,
  );
  expect(watchedOut("p1", watchKey(first), 1_000 + ASSISTANT_PLAN_WATCH_ASK_AFTER_MS)).toBe(true);
  expect(
    watchedOut("p1", watchKey(ranThen({}, 2)), 1_000 + ASSISTANT_PLAN_WATCH_ASK_AFTER_MS),
  ).toBe(false);
});

// A WATCH'S QUESTION FALLS DUE AT A TIME A CARD CAN SET ITS CLOCK BY: its
// first look plus the window, which that first look tells every card of; a
// later look moves neither. Mutation: say no time, or tell no card, and the
// card's clock is never set.
test("a watch's question falls due ten minutes after its first look, which tells the card", () => {
  const key = watchKey(ranThen({}, 1));
  expect(watchedOutAt("p1", key)).toBeUndefined();
  const before = runnerVersion();
  noteWatching("p1", key, 1_000);
  expect(runnerVersion()).toBeGreaterThan(before);
  expect(watchedOutAt("p1", key)).toBe(1_000 + ASSISTANT_PLAN_WATCH_ASK_AFTER_MS);
  const after = runnerVersion();
  noteWatching("p1", key, 500_000);
  expect(runnerVersion()).toBe(after);
  expect(watchedOutAt("p1", key)).toBe(1_000 + ASSISTANT_PLAN_WATCH_ASK_AFTER_MS);
});

// A STEP SEEN DONE IS WATCHED AFRESH once current again: a check step follows
// no run or change, so Do it again would find its old clock under the same
// key, out already, and ask the ten-minute question at once; the step seen
// done drops it, and tells the card, while another step's clock stands.
// Mutation: keep a done step's clock, and this fails.
test("a step seen done drops its watch's clock, and tells the card", () => {
  const key = watchKey(step({ kind: "check", watch: "check" }));
  const other = watchKey(step({ id: "t", kind: "check", watch: "check" }));
  noteWatching("p1", key, 1_000);
  noteWatching("p1", other, 1_000);
  sawDone("p1", []);
  const before = runnerVersion();
  sawDone("p1", ["s"]);
  expect(runnerVersion()).toBeGreaterThan(before);
  expect(watchedOutAt("p1", key)).toBeUndefined();
  expect(watchedOutAt("p1", other)).toBe(1_000 + ASSISTANT_PLAN_WATCH_ASK_AFTER_MS);
});

// EACH RUN IS ITS OWN ROUND: a refuted step's run again, and the question
// after it, are claimed once for the run they follow, so the plan read again
// repeats neither, a new run is a new action, and a run that came back not
// done still waits for the person's Try again. Mutation: key the claim by the
// step alone, which never runs a refuted step again, or by anything that
// changes on a read, and this fails.
test("a run again and a question are claimed once for the run they follow", () => {
  arm("p1", { later: ["s"] });
  expect(claim("p1", "s", false, roundOf({ kind: "browser" }))).toBe(true);
  const again = { kind: "browser" as const, again: "run-1" };
  expect(claim("p1", "s", false, roundOf(again))).toBe(true);
  expect(claim("p1", "s", false, roundOf(again))).toBe(false);
  const ask = { kind: "ask" as const, about: "missing" as const, after: "run-2" };
  expect(claim("p1", "s", false, roundOf(ask))).toBe(true);
  expect(claim("p1", "s", false, roundOf(ask))).toBe(false);
  // NOT DONE: no round of its own, so it waits for the person's press.
  expect(claim("p1", "s", false, roundOf({ kind: "browser" }))).toBe(false);
  arm("p1", { own: ["s"], at: 1 });
  expect(claim("p1", "s", false, roundOf(again))).toBe(true);
  expect(claim("p1", "s", false, roundOf({ kind: "browser" }))).toBe(true);
});

// AN AGENT'S IDENTITY IS READ AT THE VENDOR ONCE AFTER THE RUN THAT DID ITS
// STEP, IN THIS TAB: a card drawn again or a reload never asks the vendor, or
// the person's step-up, again by itself; a new run reads once more. Mutation:
// keep the guard per card, as it was, and this fails.
test("an agent's identity is read at the vendor once per run in this tab, across a reload", () => {
  expect(claimReread("p1", "invite", "run-1")).toBe(true);
  expect(claimReread("p1", "invite", "run-1")).toBe(false);
  reloadRunnerForTest();
  expect(claimReread("p1", "invite", "run-1")).toBe(false);
  expect(claimReread("p1", "invite", "run-2")).toBe(true);
  expect(claimReread("p1", "other", "run-1")).toBe(true);
});

// A SEAT GOAL'S REVISION IS NEW STEPS TO THE RUNNER: the engine keys a seat
// goal's steps by the agent, the lane and the level, so the Read turn-on that
// replaced a pending Administer one, and QA's invite that replaced SRE's,
// carry no proposal, run or claim of the old. The new turn-on is prepared,
// never approved on the old proposal, and once the old one was applied the
// new step is prepared rather than watched forever; QA's invite runs in the
// browser, never confirmed on SRE's run. Mutation: carry a claim or a run
// across step ids, and this fails.
test("a seat goal's revised steps are new steps to the runner", () => {
  const at = facts({ inReach: true, goal: false });
  const administer = step({
    id: "seat-on:aaaaaaaaaa",
    kind: "change",
    change: {
      tool: "set_seat_access",
      summary: "SRE gets Administer",
      proposal_id: "p-old",
      proposal_state: "proposed",
    },
  });
  expect(runnerAct(administer, at)).toEqual({ kind: "approve" });
  arm("p1", { later: [administer.id] });
  expect(claim("p1", administer.id, false)).toBe(true);
  const read = step({
    id: "seat-on:bbbbbbbbbb",
    kind: "change",
    change: { tool: "set_seat_access", summary: "SRE gets Read" },
  });
  expect(runnerAct(read, at)).toEqual({ kind: "prepare" });
  arm("p1", { own: [read.id], at: 1 });
  expect(claim("p1", read.id, false)).toBe(true);
  const sreInvite = ranThen({ id: "seat-invite:aaaaaaaaaa", watch: "read", field: undefined }, 1);
  expect(runnerAct(sreInvite, at)).toEqual({ kind: "confirm" });
  const qaInvite = step({ id: "seat-invite:cccccccccc", kind: "outside", watch: "read" });
  expect(runnerAct(qaInvite, at)).toEqual({ kind: "browser" });
  arm("p1", { later: [qaInvite.id] });
  expect(claim("p1", qaInvite.id, false)).toBe(true);
});

test("every act that starts an answer waits on one under way, and saving a key does not", () => {
  // THE ENGINE TAKES ONE ANSWER AT A TIME: a browser run, a prepared or filled
  // change and a question are each a turn, so each waits for the open one;
  // a key's save is no turn, and holding it would hold nothing back.
  for (const kind of ["browser", "prepare", "fill", "ask"] as const) {
    expect(startsAnswer({ kind }), kind).toBe(true);
  }
  expect(startsAnswer({ kind: "save_key", file: file("app"), identity })).toBe(false);
});
