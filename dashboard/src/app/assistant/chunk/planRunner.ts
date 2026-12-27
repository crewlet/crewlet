/**
 * THE PLAN RUNNER (ADR-0186): what the dashboard does by itself on a plan the
 * person started with their press on Let Ask Crewlet do it. On the current step
 * it starts the browser run, saves a key the app holds for an agent's
 * identity, prepares or fills a change for the person's approval, or watches
 * a step it can see done; the person approves, signs in and confirms who they
 * are. Nothing here decides a step: the engine does, and the runner only asks.
 *
 * ARMED BY THE PERSON'S RECORDED PRESS: each step's one-shot action runs
 * once, and again only at a press that asks for that step: Let Ask Crewlet do
 * it (the step current then), Continue and Try again on it, a change's own
 * Prepare or Do it on it while it is held for a press, which is that act
 * itself, or Do it again on it or a step before it. The engine counts each
 * press that asks for a step again, the same asked of Ask Crewlet in the chat
 * included, and a view follows one it did not make from the count rising
 * ([sawPresses]), a key's save apart. So a plan read again (a focus, a turn
 * ending, a file arriving) never repeats an action, and a refusal (the app's
 * question declined, a confirmation closed) parks the step with one press to
 * try again. The choice takes the plan as it stood on the revision the person
 * saw, whatever text its author read first, so a step unchanged since runs by
 * itself, a key's save included. A step made current again by anything else
 * (Ask Crewlet's own reopen), and one a revision added or changed after the
 * choice, waits for their Continue, as the engine marks it and as this view
 * saw it: the model never starts a step or saves a key. A mark this view saw
 * holds the step until a press on it (made here, followed, or counted by an
 * answer to an act of this view's), whatever else a later answer says, and a
 * press the hold came after lifts nothing ([sawMarked], [notePresses]).
 * The choice the engine recorded arms every page view of the plan, a reload
 * and another tab included ([rearm]); each action is first claimed on the
 * plan (`planLease.ts`), so of every view that would run it, one does, once.
 * What ran lives in this page view's memory: the drawer closing and opening
 * keeps it. A key's save is the one action a view runs only after a press
 * made in it, since the key is the app's and no record covers its save; a
 * press made before the view saw the plan leave Let Ask Crewlet do it no
 * longer counts ([leftAuto]). A key
 * this tab saved is the one fact a reload keeps (session storage), so its
 * step still says it is saved, as is each agent's identity it read again at
 * the vendor, so a card drawn again never asks the vendor, or the person's
 * step-up, a second time without a press.
 *
 * CHECKED BEFORE ITS RUN: a vendor step its own check reads is checked first,
 * unless a check read it within [ASSISTANT_PLAN_CHECK_GAP_MS] or let its run
 * start already (the run's claim is on the plan, whichever view took it, or
 * this view claims that run, at a press or by itself, [takeRun]), so a step
 * done since (by hand, or by an earlier run) asks the person nothing, and one
 * on its way at the vendor is watched; the engine checks it again before it
 * binds a run. The check and the run it lets start are one press's action:
 * the check keeps the press's ask for the run, which starts as any act does,
 * held by every gate the runner holds an act to, until a plan drawn since
 * holds no check of the step: a reopen cleared it, which spends the press
 * whichever was drawn first, and the step is checked again at the next
 * ([sawDrawn], [noteChecked]).
 *
 * ONE PRESS AT A TIME, AND EACH ANSWER ITS OWN PRESS'S: until a step's act is
 * under way (its claim, the check before its run, or its question to Ask
 * Crewlet answered), whoever began it, the step takes no press, and the
 * person's press that began it, or a change's own, is drawn waiting
 * ([noteOut]); every other move of the person's on the plan is drawn waiting
 * while it is out ([noteMove]). An answer comes back to the press it belongs
 * to: the check, or a refusal, of an act begun before a newer press asked for
 * the step (made elsewhere, or asked in the chat) says nothing of that press
 * ([noteChecked], [noteFailed]), which asks for the act anew, and a refusal of
 * the press's own act stands, though it came back before the engine took the
 * press ([forgetFailed]). Which press is newer is the engine's order: a press
 * seen while an act is out that the act's own answers count came before the
 * act, which answers it, its own press's among them, and only one they do not
 * count is newer ([sawPresses], [notePresses]).
 *
 * EVERY WATCH HAS AN EXIT: a step whose finished browser run a check since
 * reads missing is run once more by itself, then asked about, and run once
 * more at each press since its last run ([pressedSinceRun]), which a view the
 * browser does not reach leaves to one it does; one no check
 * confirms within [ASSISTANT_PLAN_WATCH_ASK_AFTER_MS] is asked about, at that
 * minute by the card's own clock ([watchedOutAt]), or once its reads go on
 * where the engine holds them ([readRefused]) or its checking where a
 * refused check ended it ([noteStopped]), since the question says Crewlet
 * checked it all that time, and never while a check of it is out, which may
 * yet read it done. Ask Crewlet asks the person one question
 * with the recommended option, and the runner keeps watching. Each of these
 * runs once for the run or change it follows, so a new run is a new action
 * and a plan read again repeats none.
 */

import {
  ASSISTANT_PLAN_CHECK_GAP_MS,
  ASSISTANT_PLAN_RUNS_BY_ITSELF,
  ASSISTANT_PLAN_WATCH_ASK_AFTER_MS,
  type AssistantPlanBrowserIdentity,
  type AssistantPlanCard,
  type AssistantPlanRun,
  type AssistantPlanStep,
  type AssistantPlanStepState,
} from "~/contract/assistant.ts";
import type { HandedFile } from "~/lib/desktop/handoff.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";

/**
 * The one quiet way out a step that waits on the person offers: its page's
 * Open, the form field a value is pasted in, the step's own check, or, for a
 * step done by hand that nothing Crewlet runs can see, the person's word.
 */
export type WayOut = "open" | "show_field" | "check" | "done";

/**
 * What the runner does on a step. EVERY STEP IS THE RUNNER'S on a plan the
 * person let Ask Crewlet do: it works it, watches it, or says in one line why
 * it waits on the person (`wait`), with at most one quiet way out; it never
 * hands a step back with the person's buttons.
 */
export type RunnerAct =
  // `again` is the finished run a check since refuted, which this one follows.
  | { kind: "browser"; again?: string }
  // A VENDOR STEP ITS OWN CHECK READS, checked before its browser run starts.
  | { kind: "check" }
  | { kind: "save_key"; file: HandedFile; identity: AssistantPlanBrowserIdentity }
  | { kind: "prepare" }
  | { kind: "fill" }
  // A STEP IN CREWLET THAT NEEDS CHOICES (which agent, level, apps): Ask
  // Crewlet prepares its change from the person's goal, or asks one question.
  // `about` a watched step: its runs refuted (`missing`), or nothing confirms
  // it (`unconfirmed`); the step is still watched `by` its check or a read,
  // and the question is asked once `after` the run or change it follows.
  | { kind: "ask"; about?: AskAbout; after?: string; by?: "check" | "read" }
  // A STEP ITS BROWSER RUN DID THAT CREWLET READS (an agent's own account
  // invited): watched, its first look reading the agent's identity at the
  // vendor again, as its sheet's own re-read does.
  | { kind: "confirm" }
  // A CHANGE PREPARED, waiting on the person's approval on its own card.
  | { kind: "approve" }
  | { kind: "watch"; by: "check" | "read" }
  // A KEY STEP WITH NO KEY IN HAND IS STILL THE RUNNER'S while it cannot yet
  // tell: the app has not said what it holds, or this tab saved the key and
  // the plan has not read the step done since (`saved`).
  | { kind: "key_wait"; identity: AssistantPlanBrowserIdentity; saved: boolean }
  // A KEY STEP THE RUNNER CANNOT DO: the app said it holds no key for it.
  | { kind: "key_missing"; identity: AssistantPlanBrowserIdentity }
  // A STEP THAT TRULY NEEDS THE PERSON says why in one line, offers at most
  // one quiet way out, and is read again meanwhile where the plan sees it done.
  | { kind: "wait"; why: string; way?: WayOut; reread?: boolean };

/** Why the runner asks about a watched step. */
export type AskAbout = "missing" | "unconfirmed";

/**
 * Whether `act`'s watch reads the plan in place, never by the check move,
 * which would record the person's word for it: a saved key confirming, an
 * agent's own account read again, a step the plan reads (asked about or
 * not), and one that waits on the person somewhere else or on a change being
 * applied. Such a watch is held while the engine refuses its read with no
 * wait ([readRefused]).
 */
export function readsInPlace(act: RunnerAct): boolean {
  switch (act.kind) {
    case "key_wait":
      return act.saved;
    case "confirm":
      return true;
    case "watch":
    case "ask":
      return act.by === "read";
    case "wait":
      return act.reread === true;
    default:
      return false;
  }
}

/** The kinds that run once a press; the others wait, or watch on a schedule. */
export type OneShot = Extract<
  RunnerAct,
  { kind: "browser" | "check" | "save_key" | "prepare" | "fill" | "ask" }
>;

const ONE_SHOT: ReadonlySet<RunnerAct["kind"]> = new Set([
  "browser",
  "check",
  "save_key",
  "prepare",
  "fill",
  "ask",
]);

/** The one-shots that start an answer of Ask Crewlet's: a browser run or a question. */
const ANSWERS: ReadonlySet<OneShot["kind"]> = new Set(["browser", "prepare", "fill", "ask"]);

/** Whether `act` starts an answer, which the engine takes only while no other runs. */
export function startsAnswer(act: OneShot): boolean {
  return ANSWERS.has(act.kind);
}

/** Whether `act` runs once a press ([OneShot]). */
export function isOneShot(act: RunnerAct): act is OneShot {
  return ONE_SHOT.has(act.kind);
}

/** The proposal states whose change is prepared again (declined, expired, gone nowhere). */
export const PREPARE_AGAIN: ReadonlySet<string> = new Set([
  "declined",
  "expired",
  "stale",
  "failed",
  "unknown",
]);

/** What the runner knows of a step beside the step itself. */
export interface StepFacts {
  /** A goal plan's step, rather than a setup's. */
  goal: boolean;
  /** The desktop app's browser can work this step. */
  inReach: boolean;
  /** The file the app holds for this step's page, and the identity it is saved as. */
  held: HandedFile | null;
  identity: AssistantPlanBrowserIdentity | null;
  /** The app said what it holds (`file.list`), or cannot say: no file held is then final. */
  listed: boolean;
  /** This tab saved the step's key, and has not seen the step done since. */
  saved: boolean;
  /** The runner has watched the step for [ASSISTANT_PLAN_WATCH_ASK_AFTER_MS] with nothing confirming it. */
  watchedOut: boolean;
  /**
   * The step's own check read it within [ASSISTANT_PLAN_CHECK_GAP_MS]
   * ([checkedWithinGap]), this view's check before its run left it to do
   * since a press asked for it and no reopen cleared it since
   * ([checkedHere]), the plan holds its run's claim, which a check let start
   * in whichever view took it, or this view took that run, at a press or by
   * itself, until a read sent after its claim is drawn ([takingRun]).
   */
  checkedNow: boolean;
}

/**
 * Whether a step's browser run left its goal met: it did the step, or found
 * it already so (ADR-0186). Any other end leaves the step to run again.
 */
export function ranItsStep(run: AssistantPlanRun | undefined): boolean {
  return run?.outcome === "done" || run?.outcome === "already";
}

/**
 * Whether a check since a step's finished browser run reads the step missing,
 * as the engine judges it (plan.Refuted): only then may it run again, so an
 * identity present or on its way is never invited twice.
 */
export function refuted(step: AssistantPlanStep): boolean {
  const run = step.run;
  const check = step.check;
  return (
    ranItsStep(run) && check?.outcome === "missing" && Date.parse(check.at) > Date.parse(run!.at)
  );
}

/**
 * Whether a press since `step`'s last run asks for one more (plan.PressedSinceRun):
 * the run answered the presses counted when it ended, so only a later one counts.
 */
export function pressedSinceRun(step: AssistantPlanStep): boolean {
  return step.run !== undefined && (step.presses ?? 0) > (step.run.presses ?? 0);
}

/**
 * Whether `step`'s own check read it within [ASSISTANT_PLAN_CHECK_GAP_MS] of
 * `now`: that reading is the step's state, and the engine checks it no sooner.
 */
export function checkedWithinGap(step: AssistantPlanStep, now: number): boolean {
  const at = Date.parse(step.check?.at ?? "");
  return Number.isFinite(at) && now - at < ASSISTANT_PLAN_CHECK_GAP_MS;
}

/**
 * Whether the browser run starts after the check before it answered `step`:
 * never where it reads the step done, or on its way at the vendor, which the
 * engine binds no run to either.
 */
export function runsAfterCheck(step: AssistantPlanStep): boolean {
  return !FINISHED.has(step.state) && step.check?.outcome !== "pending";
}

/** The states of a step that is over: its body folds behind its title, and no run follows. */
export const FINISHED: ReadonlySet<AssistantPlanStepState> = new Set([
  "done",
  "not_needed",
  "skipped",
]);

/** What a watched step's run or change is, which its watch and its question follow. */
function followed(step: AssistantPlanStep): string {
  return step.run?.turn_id ?? step.change?.proposal_id ?? "";
}

/**
 * A watched step `by` its check or a read, or the question about it once the
 * runner watched it past [ASSISTANT_PLAN_WATCH_ASK_AFTER_MS], still watched.
 */
function watched(
  step: AssistantPlanStep,
  at: StepFacts,
  act: Extract<RunnerAct, { kind: "watch" | "confirm" }>,
): RunnerAct {
  if (!at.watchedOut) return act;
  const by = act.kind === "confirm" ? "read" : act.by;
  return { kind: "ask", about: "unconfirmed", after: followed(step), by };
}

/**
 * What the runner does on `step` (ADR-0186): its check, then its browser run
 * until one did it, then its check again, or for a step Crewlet reads, its
 * identity read again; a key the app holds saved; a change prepared (or a
 * setup form's filled), then approved by the person; a step in Crewlet that needs choices asked of Ask
 * Crewlet; a step the plan sees done watched. Only a step that truly needs
 * the person waits, saying why: a value only they hold, a sign-in, another
 * integration's own setup, a step at a vendor no browser here reaches.
 */
export function runnerAct(step: AssistantPlanStep, at: StepFacts): RunnerAct {
  const by = step.watch === "read" ? "read" : "check";
  switch (step.kind) {
    case "outside":
      if (at.inReach && !ranItsStep(step.run)) {
        // CHECKED BEFORE ITS RUN: on its way at the vendor, it is watched.
        if (step.check?.outcome === "pending") return watched(step, at, { kind: "watch", by });
        return step.watch === "check" && !at.checkedNow ? { kind: "check" } : { kind: "browser" };
      }
      // A RUN A CHECK SINCE REFUTED runs once more by itself, then is asked
      // about, and runs again at a press since; one no check refuted stands,
      // and is confirmed, never run again. A PRESS SINCE THE RUN ASKED FOR A
      // RUN, which only a view the browser reaches takes: elsewhere it waits,
      // never asking in the run's place.
      if (refuted(step)) {
        const again = step.run!.attempt < ASSISTANT_PLAN_RUNS_BY_ITSELF || pressedSinceRun(step);
        if (at.inReach && again) return { kind: "browser", again: step.run!.turn_id };
        if (pressedSinceRun(step)) {
          return {
            kind: "wait",
            why: "This step runs again in the Crewlet desktop app's browser, once this conversation is open there.",
            reread: true,
          };
        }
        return { kind: "ask", about: "missing", after: step.run!.turn_id, by };
      }
      if (ranItsStep(step.run)) {
        return watched(
          step,
          at,
          step.watch === "read" ? { kind: "confirm" } : { kind: "watch", by },
        );
      }
      // A REQUIREMENT AT THE VENDOR is its own check's, as a watch is.
      if (step.watch || step.field) return watched(step, at, { kind: "watch", by });
      // DONE BY HAND, AND NOTHING CREWLET RUNS SEES IT: the one step whose
      // way out is the person's word.
      return {
        kind: "wait",
        why: `This step is yours at ${step.where}: the browser here cannot reach it.`,
        way: "done",
      };
    case "change":
      if (!at.goal && step.field) return { kind: "fill" };
      const prepared = step.change?.proposal_state;
      switch (prepared) {
        case undefined:
          return { kind: "prepare" };
        case "proposed":
          return { kind: "approve" };
        case "applied":
          return watched(step, at, { kind: "watch", by: "read" });
      }
      return PREPARE_AGAIN.has(prepared)
        ? { kind: "prepare" }
        : { kind: "wait", why: "Its approved change is being applied.", reread: true };
    case "hand_off":
      return {
        kind: "wait",
        why: at.held
          ? "The file the browser step downloaded is ready on the form: check it and save it there."
          : "Only you hold this value: paste it on the form and save it there. Ask Crewlet never sees it.",
        way: "show_field",
        reread: true,
      };
    case "first":
      return {
        kind: "wait",
        why: "This is connected on its own page, and the plan goes on by itself once it is.",
        way: "open",
        reread: true,
      };
    case "setup":
      return {
        kind: "wait",
        why: "Its own setup finishes this, and the plan goes on by itself once it does.",
        way: "open",
        reread: true,
      };
    case "wait":
      return { kind: "wait", why: "This comes back on its own." };
    case "check":
      return watched(step, at, { kind: "watch", by });
  }
  if (at.held?.where.at === "app" && at.identity !== null) {
    return { kind: "save_key", file: at.held, identity: at.identity };
  }
  // A FILE FOR AN AGENT'S OWN FORM fills it as the step's button opens it, and the
  // person saves it there beside what else the form asks.
  if (at.held?.where.at === "app") {
    return {
      kind: "wait",
      why: "The file the browser step downloaded is ready on the form: check it and save it there.",
      way: "open",
      reread: true,
    };
  }
  // A KEY STEP WITH NO KEY HELD is the runner's until that is final, and then
  // one it says it cannot do: never the person's buttons on a running plan.
  if (at.identity !== null) {
    return at.saved || !at.listed
      ? { kind: "key_wait", identity: at.identity, saved: at.saved }
      : { kind: "key_missing", identity: at.identity };
  }
  if (step.watch) return watched(step, at, { kind: "watch", by });
  // A SIGN-IN OR A VALUE ONLY THE PERSON GIVES, on its own page, which the
  // plan checks once they have.
  if (step.field) {
    return {
      kind: "wait",
      why: "This is a sign-in or a value only you give, on its own page; the plan checks it once you have.",
      way: "open",
      reread: true,
    };
  }
  return { kind: "ask" };
}

/**
 * What the dashboard does on `step` while the person walks through the plan
 * themselves: a step its browser run did that Crewlet checks or reads is
 * confirmed by that check, never by their word, so it is watched; null
 * otherwise, the step offering the person's own buttons.
 */
export function guideAct(step: AssistantPlanStep): RunnerAct | null {
  // A RUN A CHECK SINCE REFUTED is the person's to do again, with their buttons.
  if (step.kind !== "outside" || !ranItsStep(step.run) || !step.watch || refuted(step)) return null;
  return { kind: "watch", by: step.watch === "read" ? "read" : "check" };
}

/**
 * How long the runner waits between two looks at a watched step: the first
 * at once, then 10 s (the engine's own gap between two checks of a step), 15
 * s, 30 s and every minute after, so a step that needs a person somewhere
 * else costs a check a minute while it waits.
 */
const WATCH_DELAYS_MS: readonly number[] = [0, 10_000, 15_000, 30_000, 60_000];

/** The wait before look `n` of a watched step (0 is the first). */
export function watchDelay(n: number): number {
  return WATCH_DELAYS_MS[Math.min(n, WATCH_DELAYS_MS.length - 1)]!;
}

/** Whether `looks` looks have backed a watch off to its longest wait, a minute. */
export function watchedLong(looks: number): boolean {
  return looks >= WATCH_DELAYS_MS.length - 1;
}

/**
 * The round of a one-shot act: the run or change it follows, so running a
 * refuted step again, or asking about a step, is a new action each time
 * there is a new run, and never twice for one; "" for every other act.
 */
export function roundOf(act: OneShot): string {
  if (act.kind === "browser") return act.again ?? "";
  if (act.kind === "check") return CHECK_ROUND;
  if (act.kind === "ask") return act.after ?? "";
  return "";
}

/** The round of a check before a step's run, apart from the run's own ("") it lets start. */
const CHECK_ROUND = "check";

/** The key a step's watch is timed by: the step and the run or change it follows. */
export function watchKey(step: AssistantPlanStep): string {
  return `${step.id}\u0000${followed(step)}`;
}

/** The step a [watchKey] names. */
const stepOfWatch = (key: string): string => key.slice(0, key.indexOf("\u0000"));

/**
 * Where on the plan a press on a step, or a hold of it, stands: the plan's
 * version, and the step's press count. A press made here is placed by its
 * answer's version alone (its count Infinity), and one made elsewhere by
 * the count first seen to count it (its version, unknown, Infinity). The
 * engine lifts a step's hold at each press on it, so a hold drawn at a later
 * version than a press, or counting it, is newer ([heldSince]).
 */
interface OnPlan {
  version: number;
  presses: number;
}

/** What ran of one plan in this page view. */
interface Runs {
  /** A press of the person's armed the plan in this page view. */
  pressed: boolean;
  /** The engine recorded the person's Let Ask Crewlet do it, which arms every view ([rearm]). */
  recorded: boolean;
  /** The revision the person's press on Let Ask Crewlet do it took, 0 before. */
  proceeded: number;
  /**
   * The steps whose one-shot action ran since a press last asked for them, by
   * [ranKey], each with the press's ask its claim took ([claim]), which a
   * hand-back gives back ([unclaim]).
   */
  ran: Map<string, "own" | "later" | undefined>;
  /**
   * The steps a press asked for: `own` where the press was on the step itself
   * (Continue, Try again, a held change's own Prepare or Do it, its Do it
   * again), which no wait holds back, and `later` for the steps after it,
   * which only this view's hold does not.
   */
  asked: Map<string, "own" | "later">;
  /**
   * Where in the send order ([nextSend]) the newest press that asked for each
   * step began ([arm], [sawPresses]): an answer to an act begun before it is
   * an earlier press's, and says nothing of this one ([noteChecked], [noteFailed]).
   */
  askedFrom: Map<string, number>;
  /** The plan revision the asks were made on: a new revision forgets them. */
  revision: number;
  /** The steps made current again by anything but a press here, which wait for one. */
  held: Set<string>;
  /**
   * The steps this view saw the engine hold for the person's press: held
   * until a press on the step itself (one made here, followed, or counted by
   * an answer, [notePresses]), or Let Ask Crewlet do it again, lifts it here.
   */
  marked: Set<string>;
  /** The latest version, and the highest press count, each step was drawn held at ([sawMarked]). */
  holds: Map<string, OnPlan>;
  /** Where on the plan the press each `own` ask answers stands ([ask]). */
  ownAt: Map<string, OnPlan>;
  /** The steps last seen done, null before the plan was first seen. */
  seen: Set<string> | null;
  /**
   * Why a step's act did not finish, by [ranKey] of the step and its act's
   * round, with where in the send order that act began ([noteFailed]).
   */
  failed: Map<string, { said: string; at: number }>;
  /**
   * The act the plan as drawn gives the step under way, by [ranKey] (its
   * round "" for no one-shot, null for no step), and the places in the send
   * order of its last two moves, 0 before one ([sawAct]): what a refusal
   * that comes back late is weighed by ([noteFailed]).
   */
  act: { drawn: string | null; moved: number; before: number };
  /** Why the engine refused the check that ended a watch, by [watchKey] ([noteStopped]). */
  stops: Map<string, string>;
  /** Why the vendor re-read of a step's agent did not finish, by step ([noteReread]). */
  reread: Map<string, string>;
  /** The engine's newest refusal of a read of the plan, by step, while it stands ([ReadRefusal]). */
  refusals: Map<string, ReadRefusal>;
  /** The latest place in the send order ([nextSend]) of a request of the plan's the engine answered. */
  answered: number;
  /** What the runner is doing on a step now ("Saving the key"), by step. */
  busy: Map<string, string>;
  /** When this view started watching each step, by [watchKey] ([noteWatching]). */
  watching: Map<string, number>;
  /**
   * The steps whose check before their run left them to do since a press
   * asked for them, by the version of the plan the check was answered at
   * ([noteChecked]), until a plan drawn at a later version holds no check of
   * the step: a reopen cleared it ([sawDrawn]).
   */
  checked: Map<string, number>;
  /** The newest plan drawn: its version, and the steps it holds a check of ([sawDrawn]). */
  drawn: { version: number; checks: ReadonlySet<string> };
  /**
   * The steps whose first run this view took, at a press or by itself, by
   * step: where in the send order the take began, and where its claim came
   * back, Infinity while it is out ([takeRun]).
   */
  taking: Map<string, { began: number; until: number }>;
  /**
   * Each step's act not yet under way: where in the send order it began,
   * and the person's press that began it, "" for the runner's own ([noteOut]).
   */
  out: Map<string, { began: number; press: string }>;
  /** The person's moves on the plan out now, by [moveKey] ([noteMove]). */
  moves: Set<string>;
  /**
   * Each step's press count this view follows: seen, or counted by an
   * answer to its own press or act ([notePresses]); null before the plan was
   * first seen.
   */
  presses: Map<string, number> | null;
  /**
   * Each step's count seen risen while an act on it was out ([sawPresses]),
   * until an answer to that act counts it, or the act is back ([noteBack]).
   */
  rising: Map<string, number>;
}

/**
 * The engine's newest refusal of a read of the plan for a step's watch
 * ([readRefused]), of the read sent at `at` ([nextSend]): it stands until the
 * engine answers a request sent after it ([noteAnswered]), or refuses a read
 * sent after it, whose refusal takes its place. `said`, the words of one no
 * wait changes, HOLDS the watch, which reads nothing on its own, saying why
 * ([holdOf]); `due`, when the wait one named is out, times the watch's next
 * look ([readWaitFrom]). Nothing else lifts a hold: other words on the step,
 * and a press or a claim that takes them back, leave it and its words.
 */
type ReadRefusal = { at: number } & ({ said: string } | { due: number });

const ranKey = (step: string, round: string) => `${step}\u0000${round}`;

const plans = new Map<string, Runs>();
const listeners = new Set<() => void>();
/** A count of changes, which a render reads to know to draw again. */
let version = 0;
/**
 * The page view's send order: every request a plan card sends takes the next
 * place, so an answer or a refusal is weighed by when it was sent, never by
 * when it came back, across a card drawn again too ([noteAnswered]).
 */
let sends = 0;

/** The next place in the page view's send order. */
export function nextSend(): number {
  return ++sends;
}

function runsOf(plan: string): Runs {
  let r = plans.get(plan);
  if (!r) {
    r = {
      pressed: false,
      recorded: false,
      proceeded: 0,
      ran: new Map(),
      asked: new Map(),
      askedFrom: new Map(),
      revision: 0,
      held: new Set(),
      marked: new Set(),
      holds: new Map(),
      ownAt: new Map(),
      seen: null,
      failed: new Map(),
      act: { drawn: null, moved: 0, before: 0 },
      stops: new Map(),
      reread: new Map(),
      refusals: new Map(),
      answered: 0,
      busy: new Map(),
      watching: new Map(),
      checked: new Map(),
      drawn: { version: 0, checks: new Set() },
      taking: new Map(),
      out: new Map(),
      moves: new Set(),
      presses: null,
      rising: new Map(),
    };
    plans.set(plan, r);
  }
  return r;
}

function changed(): void {
  version++;
  for (const listener of listeners) listener();
}

/**
 * The person pressed, on the steps `own` (Continue, Try again, a held
 * change's own Prepare or Do it, Do it again on it) and for the steps `later`
 * (Let Ask Crewlet do it for the step under way, the steps after one done
 * again): each may act once again, an `own` step whatever holds it, a `later`
 * one unless the engine holds it for a press.
 * The engine answered the press at version `at` of the plan, so a hold of an
 * `own` step drawn at a later one spends what it asked ([sawMarked]). The
 * press began at `from` in the send order ([nextSend]), by default the next
 * place: an act begun before it is an earlier press's ([Runs.askedFrom]).
 */
export function arm(
  plan: string,
  asks:
    | { own: readonly string[]; later?: readonly string[]; at: number }
    | { own?: undefined; later: readonly string[] },
  from = sends + 1,
): void {
  const r = runsOf(plan);
  r.pressed = true;
  const at = { version: asks.own ? asks.at : Infinity, presses: Infinity };
  ask(r, plan, asks.own ?? [], asks.later ?? [], from, () => at);
  changed();
}

/**
 * Ask for `own` steps and `later` ones as a press begun at `from` does,
 * whoever pressed ([arm], [sawPresses]), the press on each `own` step
 * standing `at` it on the plan: one a hold drawn already outlived asks
 * nothing more of the step ([heldSince]).
 */
function ask(
  r: Runs,
  plan: string,
  own: readonly string[],
  later: readonly string[],
  from: number,
  at: (step: string) => OnPlan,
): void {
  for (const [steps, how] of [
    [later, "later"],
    [own, "own"],
  ] as const) {
    for (const step of steps) {
      for (const key of r.ran.keys()) if (key.startsWith(ranKey(step, ""))) r.ran.delete(key);
      forgetFailed(r, step, from);
      r.reread.delete(step);
      r.held.delete(step);
      r.checked.delete(step);
      forgetSaved(plan, step);
      r.askedFrom.set(step, from);
      if (how === "own") {
        const pressed = at(step);
        if (heldSince(r, step, pressed)) continue;
        r.ownAt.set(step, pressed);
        r.marked.delete(step);
      }
      r.asked.set(step, how);
    }
  }
}

/**
 * Whether a hold of `step` drawn is newer than `press`, by default the one
 * its `own` ask answers ([OnPlan]): the engine held the step again since
 * (Ask Crewlet's reopen of it or of a step before it), so it waits for a
 * press.
 */
function heldSince(r: Runs, step: string, press = r.ownAt.get(step)): boolean {
  const hold = r.holds.get(step);
  return (
    hold !== undefined &&
    press !== undefined &&
    (hold.version > press.version || hold.presses >= press.presses)
  );
}

/**
 * The plan as seen now, by each step's press count: a count risen since this
 * view last followed it is a press made elsewhere (asked of Ask Crewlet in
 * the chat, or in another view), which asks for the step as a press on it
 * here does, except that it arms no key's save ([mayRun]'s `needsPress`).
 * Counts seen first arm nothing. A rise seen while an act of this view's on
 * the step is out ([noteOut]) may be that act's own press, applied before
 * its answer came back, or one the act came after: an answer to the act
 * says which ([notePresses]), and with none it is a newer press ([noteBack]).
 */
export function sawPresses(plan: string, counts: ReadonlyMap<string, number>): void {
  const r = runsOf(plan);
  if (r.presses === null) {
    r.presses = new Map(counts);
    return;
  }
  const rose: string[] = [];
  for (const [step, n] of counts) {
    if (n <= (r.presses.get(step) ?? 0)) continue;
    if (r.out.has(step)) {
      r.rising.set(step, Math.max(n, r.rising.get(step) ?? 0));
      continue;
    }
    r.presses.set(step, n);
    rose.push(step);
  }
  if (rose.length > 0) follow(r, plan, rose);
}

/** Follow presses made elsewhere on `steps`, seen only now ([sawPresses]). */
function follow(r: Runs, plan: string, steps: readonly string[]): void {
  // MADE BEFORE IT WAS SEEN: every request sent so far is an earlier press's,
  // and a hold that counts the press came after it.
  ask(r, plan, steps, [], sends + 1, (step) => ({
    version: Infinity,
    presses: r.presses?.get(step) ?? Infinity,
  }));
  changed();
}

/**
 * An answer to a request of this view's own press or act on `step` (the
 * press's move, the act's claim or its check) counts `n` presses on it: each
 * was made before that request, so the press, or the act, answers it, and a
 * rise seen up to it asks for nothing more ([sawPresses]). One made since
 * every hold of the step this view saw lifted them, as the engine does at
 * each press ([sawMarked]); where the act has still to take what answers it
 * (`keeps`: the run its check lets start, or the act a card no longer drawn
 * hands back), that press asks for it as a press on the step does ([ask]).
 */
export function notePresses(plan: string, step: string, n: number, keeps = false): void {
  const r = runsOf(plan);
  if (r.presses === null) return;
  if (n > (r.presses.get(step) ?? 0)) r.presses.set(step, n);
  if ((r.rising.get(step) ?? Infinity) <= n) r.rising.delete(step);
  if (!r.marked.has(step) || (r.holds.get(step)?.presses ?? Infinity) >= n) return;
  r.marked.delete(step);
  if (keeps) {
    r.asked.set(step, "own");
    r.ownAt.set(step, { version: Infinity, presses: n });
  }
  changed();
}

/**
 * The engine records the person's Let Ask Crewlet do it on the plan: this view
 * runs it as the view they pressed in does, a step held for their press and a
 * key's save apart ([mayRun]).
 */
export function rearm(plan: string): void {
  const r = runsOf(plan);
  if (r.recorded) return;
  r.recorded = true;
  changed();
}

/**
 * `step`'s action in `round` was handed back unstarted (the engine turned it
 * away for an answer still running, or the card that took it is no longer
 * drawn): it may run again, as though it never ran, for the press that asked
 * for it, unless a newer one asked for the step since, or a hold drawn since
 * spent that press ([heldSince]).
 */
export function unclaim(plan: string, step: string, round: string): void {
  const r = plans.get(plan);
  const key = ranKey(step, round);
  if (!r?.ran.has(key)) return;
  const took = r.ran.get(key);
  r.ran.delete(key);
  if (took !== undefined && !r.asked.has(step) && !(took === "own" && heldSince(r, step))) {
    r.asked.set(step, took);
  }
  changed();
}

/** The plan is at `revision`: asks made on an earlier one are forgotten, those its acts took included. */
export function onRevision(plan: string, revision: number): void {
  const r = runsOf(plan);
  if (r.revision === revision) return;
  r.revision = revision;
  r.asked.clear();
  for (const key of r.ran.keys()) r.ran.set(key, undefined);
  changed();
}

/**
 * The engine holds the steps `held` for the person's press, by each one's
 * press count, at `version` of the plan: remembered here, so an answer that
 * no longer carries a mark (a move landing between two reads) never lets the
 * runner start a step the person has not pressed on. A hold newer than the
 * press that asked for its step spends that ask ([heldSince]): Ask Crewlet
 * held the step again since, so it waits for another press.
 */
export function sawMarked(plan: string, held: ReadonlyMap<string, number>, version: number): void {
  const r = runsOf(plan);
  let moved = false;
  for (const [step, presses] of held) {
    const was = r.holds.get(step);
    r.holds.set(step, {
      version: Math.max(version, was?.version ?? 0),
      presses: Math.max(presses, was?.presses ?? 0),
    });
    if (!r.marked.has(step)) {
      r.marked.add(step);
      moved = true;
    }
    if (r.asked.get(step) === "own" && heldSince(r, step)) {
      r.asked.delete(step);
      moved = true;
    }
  }
  if (moved) changed();
}

/** Whether this view saw the engine hold `step` for a press not yet made on it. */
export function sawMarkOn(plan: string, step: string): boolean {
  return plans.get(plan)?.marked.has(step) ?? false;
}

/** The person pressed Let Ask Crewlet do it on `revision` of the plan. */
export function proceededOn(plan: string, revision: number): void {
  const r = runsOf(plan);
  r.proceeded = revision;
  // THE PRESS TAKES THE PLAN AS IT STANDS, as the engine clears its marks.
  r.marked.clear();
  changed();
}

/** The revision the person pressed Let Ask Crewlet do it on in this page view, 0 for none. */
export function proceededAt(plan: string): number {
  return plans.get(plan)?.proceeded ?? 0;
}

/**
 * The view saw `plan` leave Let Ask Crewlet do it (Walk me through it, or a
 * stop): a press made here before arms it no more, so a later choice of it
 * made elsewhere (the chat's included) saves no key here without a press since.
 */
export function leftAuto(plan: string): void {
  const r = plans.get(plan);
  if (!r?.pressed) return;
  r.pressed = false;
  changed();
}

/** Whether a press of the person's armed `plan` in this page view. */
export function armed(plan: string): boolean {
  return plans.get(plan)?.pressed ?? false;
}

/**
 * The plan as seen now, by its done steps: a step seen done before and not
 * done now was made current again, and unless a press here asked for it (the
 * person's own Do it again) it waits for one.
 */
export function sawDone(plan: string, done: readonly string[]): void {
  const r = runsOf(plan);
  const now = new Set(done);
  const held = r.held.size;
  let moved = false;
  if (r.seen !== null) {
    for (const step of r.seen) if (!now.has(step) && !r.asked.has(step)) r.held.add(step);
  }
  // A STEP SEEN DONE is the plan's word on it: made current again later, it
  // is a new step to work, whose key is saved anew, whose watch is timed from
  // a new first look ([noteWatching]), and which no check refused before ends.
  for (const step of now) moved = forgetSaved(plan, step) || moved;
  for (const watches of [r.stops, r.watching]) {
    for (const key of watches.keys()) {
      if (now.has(stepOfWatch(key))) moved = watches.delete(key) || moved;
    }
  }
  r.seen = now;
  if (moved || r.held.size !== held) changed();
}

/**
 * Whether `step`'s one-shot action may run now in `round` (`leaseRound` in
 * `planLease.ts`, a check's own [roundOf]): a press armed the plan (one in
 * this page view where the action `needsPress`, else the engine's record of
 * it too), the step has not run in that round since a press asked for it,
 * and nothing holds it back (`waits`, or a mark this view saw: the engine
 * holds it for a press, which only a press on the step itself lifts; or this
 * view saw it made current again, which any press that asked for it lifts).
 */
export function mayRun(
  plan: string,
  step: string,
  waits: boolean,
  round = "",
  needsPress = false,
): boolean {
  const r = plans.get(plan);
  if (!r || !(r.pressed || (r.recorded && !needsPress)) || r.ran.has(ranKey(step, round))) {
    return false;
  }
  const asked = r.asked.get(step);
  return waits || r.marked.has(step) ? asked === "own" : asked !== undefined || !r.held.has(step);
}

/**
 * Take `step`'s one-shot action in `round` where it [mayRun]: true once until
 * a press asks again. The act began at `from` in the send order ([nextSend]),
 * by default the next place, so why an act begun before it did not finish is
 * forgotten, and why its own did, come back first, kept ([forgetFailed]).
 */
export function claim(
  plan: string,
  step: string,
  waits: boolean,
  round = "",
  needsPress = false,
  from = sends + 1,
): boolean {
  if (!mayRun(plan, step, waits, round, needsPress)) return false;
  const r = runsOf(plan);
  // A CHECK BEFORE A RUN keeps the press's ask for the run it lets start
  // ([noteChecked]); any other act takes it, until a hand-back gives it back ([unclaim]).
  const took = round === CHECK_ROUND ? undefined : r.asked.get(step);
  r.ran.set(ranKey(step, round), took);
  if (round !== CHECK_ROUND) r.asked.delete(step);
  forgetFailed(r, step, from);
  r.reread.delete(step);
  changed();
  return true;
}

/**
 * The check before `step`'s run, begun at `began` in the send order
 * ([nextSend]), answered `answer`, the plan as the engine recorded it or,
 * after its 429 inside the gap, as read then; null where it was refused.
 * Where that leaves the step to do ([runsAfterCheck]), with a reading or with
 * none a reopen left, the run is the press's next act on the step, whatever
 * age the plan drawn gives the check, until a plan drawn later than `answer`
 * holds no check of the step ([sawDrawn]); otherwise (done, on its way,
 * stopped, refused, or cleared since) the press is spent, and the step waits
 * on another. A check begun before a newer press asked for the step is that
 * earlier press's, and changes neither ([Runs.askedFrom]).
 */
export function noteChecked(
  plan: string,
  step: string,
  began: number,
  answer: AssistantPlanCard | null,
): void {
  const r = runsOf(plan);
  if (began < (r.askedFrom.get(step) ?? 0)) return;
  const now = answer && !answer.stopped ? answer.steps.find((s) => s.id === step) : undefined;
  const version = answer?.version ?? 0;
  if (now !== undefined && runsAfterCheck(now) && !clearedSince(r, step, version)) {
    r.checked.set(step, version);
  } else {
    r.asked.delete(step);
  }
  changed();
}

/** Whether the newest plan drawn is later than `version` and holds no check of `step`. */
function clearedSince(r: Runs, step: string, version: number): boolean {
  return r.drawn.version > version && !r.drawn.checks.has(step);
}

/**
 * Whether this view's check before `step`'s run left it to do since a press
 * asked for it, and no reopen cleared it since ([noteChecked]).
 */
export function checkedHere(plan: string, step: string): boolean {
  return plans.get(plan)?.checked.has(step) ?? false;
}

/**
 * This view takes `step`'s first run, begun at `began` in the send order
 * ([nextSend]): the runner's own claim of it, or a press here the engine
 * took, which clears the run's claim and this view's check of it ([arm]).
 * The claim taken next is not drawn, so the run stays the step's act
 * ([StepFacts]'s `checkedNow`), whatever age its check has meanwhile, until a
 * read sent after that claim came back is drawn ([tookRun], [sawDrawn]),
 * which then says where the step stands. A later take replaces an earlier.
 */
export function takeRun(plan: string, step: string, began: number): void {
  runsOf(plan).taking.set(step, { began, until: Infinity });
  changed();
}

/**
 * The claim of the take begun at `began` of `step`'s run ([takeRun]) came
 * back, answered or refused, at `at` in the send order; null forgets the run
 * it took, which no claim of it holds: none was made, or one was handed back
 * for a card no longer drawn. Any other claim of the run, an earlier take's,
 * leaves alone what a later one took.
 */
export function tookRun(plan: string, step: string, began: number, at: number | null): void {
  const r = plans.get(plan);
  if (r?.taking.get(step)?.began !== began) return;
  if (at === null) r.taking.delete(step);
  else r.taking.set(step, { began, until: at });
  changed();
}

/** Whether this view took `step`'s first run and no read drawn since says where it stands ([takeRun]). */
export function takingRun(plan: string, step: string): boolean {
  return plans.get(plan)?.taking.has(step) ?? false;
}

/**
 * `card`, the plan as answered to a request sent `at` ([nextSend]), is drawn:
 * a run this view took whose claim came back before that request is the
 * plan's to say ([takeRun]), and a check before a step's run lets no run
 * start once the newest version drawn in any card of the plan, later than
 * the answer the check was read off, holds no check of the step, which a
 * reopen cleared: the press it answered is spent, as one whose check is
 * read after that reopen is ([noteChecked]), so the step waits on another.
 */
export function sawDrawn(card: AssistantPlanCard, at: number): void {
  const r = runsOf(card.plan_id);
  const version = card.version ?? 0;
  if (version >= r.drawn.version) {
    const checks = new Set(card.steps.filter((s) => s.check !== undefined).map((s) => s.id));
    r.drawn = { version, checks };
  }
  let moved = false;
  for (const [step, { until }] of r.taking) if (until < at) moved = r.taking.delete(step) || moved;
  for (const [step, recorded] of r.checked) {
    if (!clearedSince(r, step, recorded)) continue;
    r.checked.delete(step);
    r.asked.delete(step);
    moved = true;
  }
  if (moved) changed();
}

/**
 * `step`'s act began at `began` in the send order ([nextSend]), and is out
 * until it is under way ([noteBack]): what it sends (the press's move, its
 * claim, the check before its run, its question to Ask Crewlet) is answered,
 * or the app's question, or a key's save, says what it does. The step takes
 * no press meanwhile, and `press`, the person's press that began it ("" for
 * the runner's own act), is drawn waiting, so that no second press asks the
 * engine, the app or Ask Crewlet again. A later act replaces an earlier.
 */
export function noteOut(plan: string, step: string, began: number, press = ""): void {
  runsOf(plan).out.set(step, { began, press });
  changed();
}

/**
 * What `step`'s act begun at `began` sent came back ([noteOut]): a later
 * act's stays out. A rise in its press count seen meanwhile that no answer
 * to the act counted is a press made after it, followed now ([sawPresses]).
 */
export function noteBack(plan: string, step: string, began: number): void {
  const r = plans.get(plan);
  if (r?.out.get(step)?.began !== began) return;
  r.out.delete(step);
  const n = r.rising.get(step);
  r.rising.delete(step);
  if (n !== undefined && r.presses !== null && n > (r.presses.get(step) ?? 0)) {
    r.presses.set(step, n);
    follow(r, plan, [step]);
    return;
  }
  changed();
}

/** `step`'s act not yet under way, and the press that began it, or undefined ([noteOut]). */
export function outOn(plan: string, step: string): { began: number; press: string } | undefined {
  return plans.get(plan)?.out.get(step);
}

const moveKey = (move: string, step: string) => `${move}\u0000${step}`;

/**
 * The person's `move` on `step` ("" for the plan's own, a stop) is out until
 * [moveBack]: its press, in every card of the plan, is drawn working, which
 * takes no press, so no second one goes under an operation key of its own
 * while it is out ([movingOn]).
 */
export function noteMove(plan: string, move: string, step: string): void {
  runsOf(plan).moves.add(moveKey(move, step));
  changed();
}

/** The person's `move` on `step` came back, answered or refused ([noteMove]). */
export function moveBack(plan: string, move: string, step: string): void {
  if (plans.get(plan)?.moves.delete(moveKey(move, step))) changed();
}

/** Whether the person's `move` on `step` is out ([noteMove]). */
export function movingOn(plan: string, move: string, step: string): boolean {
  return plans.get(plan)?.moves.has(moveKey(move, step)) ?? false;
}

/**
 * Say why `step`'s act of `round` (`leaseRound` in `planLease.ts`), begun at
 * `at` in the send order ([nextSend]), did not finish; null clears it.
 * WEIGHED BY WHEN THE ACT BEGAN, whenever it comes back ([sawAct]): the
 * refusal of an act the plan as drawn has since moved the step under way on
 * from, to another act or away and back, is not kept, so none comes back
 * with its act; that of an act a press ran ahead of the plan drawn is kept
 * until the plan moves the step to another act, and said once it draws it;
 * that of an act begun before a newer press asked for the step is that
 * earlier press's, and never said ([Runs.askedFrom]).
 */
export function noteFailed(
  plan: string,
  step: string,
  round: string,
  at: number,
  said: string | null,
): void {
  const r = runsOf(plan);
  const key = ranKey(step, round);
  const stale =
    at < (r.askedFrom.get(step) ?? 0) ||
    r.act.before >= at ||
    (r.act.moved >= at && r.act.drawn !== key);
  if (said === null) r.failed.delete(key);
  else if (stale) return;
  else r.failed.set(key, { said, at });
  changed();
}

/**
 * Why `step`'s act of `round` did not finish, or undefined: the one refusal
 * a press on the step tries again while the step's act is that one
 * ([sawAct]), never a check that ended its watch ([stoppedOf]), a hold on
 * its watch's reads ([holdOf]) nor its agent's re-read at the vendor
 * ([rereadFailedOf]).
 */
export function failedOf(plan: string, step: string, round: string): string | undefined {
  return plans.get(plan)?.failed.get(ranKey(step, round))?.said;
}

/**
 * Forget why each of `step`'s acts begun before `from` in the send order did
 * not finish: a press asked for the step, or its act was claimed. A refusal
 * of the press's or the claim's own act, which can come back before the
 * engine took the press (the app's question, asked at the press itself),
 * stands.
 */
function forgetFailed(r: Runs, step: string, from: number): void {
  for (const [key, { at }] of r.failed) {
    if (key.startsWith(ranKey(step, "")) && at < from) r.failed.delete(key);
  }
}

/**
 * The plan as drawn gives `step`, the step under way, the one-shot act of
 * `round` (null for none, and for no step): a refusal of any other act, or
 * of another step's, goes ([failedOf]). It no longer says why what the step
 * does did not finish, so it is not said beside another act, nor again
 * should the step come back to its act. A move to another act is placed
 * after every request sent before it, by which a refusal that comes back
 * later is weighed ([noteFailed]).
 */
export function sawAct(plan: string, step: string | null, round: string | null): void {
  const r = plans.get(plan);
  if (!r) return;
  const drawn = step === null ? null : ranKey(step, round ?? "");
  if (drawn !== r.act.drawn) r.act = { drawn, moved: sends, before: r.act.moved };
  let moved = false;
  for (const key of r.failed.keys()) {
    if (key !== drawn) moved = r.failed.delete(key) || moved;
  }
  if (moved) changed();
}

/**
 * Say why the engine refused a check of the watch `key` ([watchKey]), which
 * ends it in every card of the plan, a card drawn anew included: its looks
 * check nothing on their own until the person's Check now, a look made
 * again, takes it back (null). Nothing else does, a press or a claim that
 * takes back the act's words included, but its step seen done ([sawDone]).
 */
export function noteStopped(plan: string, key: string, said: string | null): void {
  const r = runsOf(plan);
  if (said !== null) r.stops.set(key, said);
  else if (!r.stops.delete(key)) return;
  changed();
}

/** Why the engine refused the check that ended the watch `key`, or undefined ([noteStopped]). */
export function stoppedOf(plan: string, key: string): string | undefined {
  return plans.get(plan)?.stops.get(key);
}

/**
 * The engine refused a read of the plan sent `at` ([nextSend]), whatever sent
 * it, while `step`'s watch reads the plan in place: the step's newest refusal
 * ([ReadRefusal]), holding the watch in the words `said` of one no wait
 * changes, or timing its next look at `due`, when the wait one named is out,
 * which lifts a hold. A refusal of a read sent before the latest one the
 * engine answered, or before the step's newest refusal, is stale and changes
 * nothing, whichever came back first. Answers whether the refusal counts:
 * false where stale.
 */
export function readRefused(
  plan: string,
  step: string,
  at: number,
  refusal: { said: string } | { due: number },
): boolean {
  const r = runsOf(plan);
  const was = r.refusals.get(step);
  if (at <= r.answered || at <= (was?.at ?? 0)) return false;
  r.refusals.set(step, { at, ...refusal });
  // A HOLD IS DRAWN; a wait only times the watch, which asks for it ([readWaitFrom]).
  if ("said" in refusal || (was !== undefined && "said" in was)) changed();
  return true;
}

/**
 * The engine answered a request of `plan`'s sent `at` ([nextSend]): a step's
 * refusal of a read sent before it goes ([ReadRefusal]), a hold with its
 * words, and a wait, which then times no look.
 */
export function noteAnswered(plan: string, at: number): void {
  const r = runsOf(plan);
  r.answered = Math.max(r.answered, at);
  let lifted = false;
  for (const [step, refusal] of r.refusals) {
    if (refusal.at < at) {
      r.refusals.delete(step);
      lifted ||= "said" in refusal;
    }
  }
  if (lifted) changed();
}

/** Whether the engine answered a request of `plan`'s sent after `at` ([noteAnswered]). */
export function answeredAfter(plan: string, at: number): boolean {
  return (plans.get(plan)?.answered ?? 0) > at;
}

/**
 * Say why the vendor re-read of `step`'s agent did not finish ([claimReread]);
 * null, its answer, clears it. Neither touches a hold on the step's reads.
 */
export function noteReread(plan: string, step: string, said: string | null): void {
  const r = runsOf(plan);
  if (said !== null) r.reread.set(step, said);
  else if (!r.reread.delete(step)) return;
  changed();
}

/** Why the vendor re-read of `step`'s agent did not finish, or undefined ([noteReread]). */
export function rereadFailedOf(plan: string, step: string): string | undefined {
  return plans.get(plan)?.reread.get(step);
}

/** Whether `step`'s watch reads nothing on its own: the engine refused its read with no wait ([ReadRefusal]). */
export function readHeldOn(plan: string, step: string): boolean {
  return holdOf(plan, step) !== undefined;
}

/** Why `step`'s watch reads nothing on its own, or undefined ([ReadRefusal]). */
export function holdOf(plan: string, step: string): string | undefined {
  const refusal = plans.get(plan)?.refusals.get(step);
  return refusal !== undefined && "said" in refusal ? refusal.said : undefined;
}

/**
 * When `step`'s watch looks next after a look whose read was sent `at`, where
 * the engine's newest refusal of a read for it, of one sent then or since,
 * named a wait ([ReadRefusal]): that wait's end, which takes the place of the
 * look's own next, sooner or later, whether it came back before the look or
 * after. Undefined where none did: a wait named for a read sent before the
 * look's is older than the look's own answer, which times the next look.
 */
export function readWaitFrom(plan: string, step: string, at: number): number | undefined {
  const refusal = plans.get(plan)?.refusals.get(step);
  return refusal !== undefined && "due" in refusal && refusal.at >= at ? refusal.due : undefined;
}

/** Say what the runner does on `step` now; null when it is done with it. */
export function noteBusy(plan: string, step: string, doing: string | null): void {
  const r = runsOf(plan);
  if (doing === null) r.busy.delete(step);
  else r.busy.set(step, doing);
  changed();
}

/** What the runner does on `step` now, or undefined. */
export function busyOf(plan: string, step: string): string | undefined {
  return plans.get(plan)?.busy.get(step);
}

/**
 * This view looks at the watched step `key` ([watchKey]): its watch is timed
 * from the first look, which every card is told of, to set its clock by
 * ([watchedOutAt]), until its step is seen done ([sawDone]).
 */
export function noteWatching(plan: string, key: string, now: number): void {
  const r = runsOf(plan);
  if (r.watching.has(key)) return;
  r.watching.set(key, now);
  changed();
}

/** When this view will have watched `key` for [ASSISTANT_PLAN_WATCH_ASK_AFTER_MS]; undefined before its first look. */
export function watchedOutAt(plan: string, key: string): number | undefined {
  const since = plans.get(plan)?.watching.get(key);
  return since === undefined ? undefined : since + ASSISTANT_PLAN_WATCH_ASK_AFTER_MS;
}

/** Whether this view has watched `key` for [ASSISTANT_PLAN_WATCH_ASK_AFTER_MS] by `now`. */
export function watchedOut(plan: string, key: string, now: number): boolean {
  const due = watchedOutAt(plan, key);
  return due !== undefined && now >= due;
}

/**
 * How many entries a tab remembers of each fact below: far more than one
 * plan's steps, so a step is never forgotten while its plan runs.
 */
const TAB_MAX = 32;

/**
 * A fact this tab keeps across a reload (session storage, which another tab
 * never reads), as plan and step ids only: read from storage once, kept to
 * its newest [TAB_MAX] entries.
 */
function tabSet(key: string) {
  let held: Set<string> | null = null;
  // STORAGE IS UNTRUSTED INPUT: anything but a list of strings is none.
  const read = (): Set<string> => {
    if (held) return held;
    let raw: unknown = [];
    try {
      raw = JSON.parse(sessionStorage.getItem(key) ?? "[]");
    } catch {
      raw = [];
    }
    held = new Set(Array.isArray(raw) ? raw.filter((v): v is string => typeof v === "string") : []);
    return held;
  };
  const keep = (entries: Set<string>) => {
    held = new Set([...entries].slice(-TAB_MAX));
    try {
      sessionStorage.setItem(key, JSON.stringify([...held]));
    } catch {
      // A blocked store: the fact lives for this page view only.
    }
  };
  return {
    has: (entry: string) => read().has(entry),
    /** Remember `entry` as the newest. */
    add(entry: string) {
      const entries = read();
      entries.delete(entry);
      entries.add(entry);
      keep(entries);
    },
    /** Forget `entry`; true where it was remembered. */
    delete(entry: string): boolean {
      const entries = read();
      if (!entries.delete(entry)) return false;
      keep(entries);
      return true;
    },
    /** Read storage again on next use, as a reload does. */
    reread() {
      held = null;
    },
    clear() {
      held = null;
      try {
        sessionStorage.removeItem(key);
      } catch {
        // A blocked store holds nothing to clear.
      }
    },
  };
}

/** The key steps this tab saved a key for, until the plan reads each done. */
const savedKeys = tabSet(STORAGE_KEYS.planKeysSaved);

/** The agents' identities this tab read again at the vendor, by the run that did each step. */
const rereadSeats = tabSet(STORAGE_KEYS.planSeatsReread);

const savedKey = (plan: string, step: string) => `${plan}\u0000${step}`;

/** Forget that `step`'s key was saved; true where it was remembered. */
function forgetSaved(plan: string, step: string): boolean {
  return savedKeys.delete(savedKey(plan, step));
}

/**
 * The runner saved `step`'s key: the step is its own until the plan reads it
 * done, across a reload of this tab.
 */
export function noteSaved(plan: string, step: string): void {
  savedKeys.add(savedKey(plan, step));
  changed();
}

/** Whether this tab saved `step`'s key and has not seen the step done since. */
export function savedHere(plan: string, step: string): boolean {
  return savedKeys.has(savedKey(plan, step));
}

/**
 * Take the one read of `step`'s agent's identity at the vendor that follows
 * its browser run `run` by itself: true once per run in this tab, across a
 * card drawn again and a reload, so the vendor, and the person's step-up,
 * are asked again only at their own Check now.
 */
export function claimReread(plan: string, step: string, run: string): boolean {
  const entry = `${plan}\u0000${step}\u0000${run}`;
  if (rereadSeats.has(entry)) return false;
  rereadSeats.add(entry);
  return true;
}

/** Hear the runner change; returns the function that stops listening. */
export function onRunner(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** The runner's change count, for `useSyncExternalStore`. */
export function runnerVersion(): number {
  return version;
}

/** Test seam: a page view no press armed, in a tab that saved no key and read no identity again. */
export function resetRunnerForTest(): void {
  plans.clear();
  savedKeys.clear();
  rereadSeats.clear();
  listeners.clear();
  version = 0;
}

/** Test seam: a reload of this tab, which keeps what it saved and read and forgets every press. */
export function reloadRunnerForTest(): void {
  plans.clear();
  savedKeys.reread();
  rereadSeats.reread();
}
