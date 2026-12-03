/**
 * THE PLAN RUNNER (ADR-0186): what the dashboard does by itself on a plan the
 * person started with their press on Let Ask Crewlet do it. On the current step
 * it starts the browser run, saves a key the app holds for an agent's
 * identity, prepares or fills a change for the person's approval, or watches
 * a step it can see done; the person approves, signs in and confirms who they
 * are. Nothing here decides a step: the engine does, and the runner only asks.
 *
 * ARMED ONLY BY THE PERSON'S OWN PRESS: each step's one-shot action runs
 * once, and again only at a press that asks for that step: Let Ask Crewlet do
 * it (the step current then), Continue and Try again on it, or Do it again on
 * it or a step before it. So a plan read again (a focus, a turn ending, a file
 * arriving) never repeats an action, and a refusal (the app's question
 * declined, a confirmation closed) parks the step with one press to try
 * again. The choice takes the plan as it stood on the revision the person
 * saw, whatever text its author read first, so a step unchanged since runs by
 * itself, a key's save included. A step made current again by anything else
 * (Ask Crewlet's own reopen), and one a revision added or changed after the
 * choice, waits for their Continue, as the engine marks it and as this view
 * saw it: the model never starts a step or saves a key. A mark this view saw
 * holds the step until a press on it, whatever a later answer says.
 * What ran lives in this page view's memory: the drawer closing and opening
 * keeps it, and a reload, or another tab, starts with nothing pressed, the
 * step offering Continue. A key this tab saved is the one fact a reload
 * keeps (session storage), so its step still says it is saved.
 */

import type {
  AssistantPlanBrowserIdentity,
  AssistantPlanRun,
  AssistantPlanStep,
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
  | { kind: "browser" }
  | { kind: "save_key"; file: HandedFile; identity: AssistantPlanBrowserIdentity }
  | { kind: "prepare" }
  | { kind: "fill" }
  // A STEP IN CREWLET THAT NEEDS CHOICES (which agent, level, apps): Ask
  // Crewlet prepares its change from the person's goal, or asks one question.
  | { kind: "ask" }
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

/** The kinds that run once a press; the others wait, or watch on a schedule. */
export type OneShot = Extract<
  RunnerAct,
  { kind: "browser" | "save_key" | "prepare" | "fill" | "ask" }
>;

const ONE_SHOT: ReadonlySet<RunnerAct["kind"]> = new Set([
  "browser",
  "save_key",
  "prepare",
  "fill",
  "ask",
]);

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
}

/**
 * Whether a step's browser run left its goal met: it did the step, or found
 * it already so (ADR-0186). Any other end leaves the step to run again.
 */
export function ranItsStep(run: AssistantPlanRun | undefined): boolean {
  return run?.outcome === "done" || run?.outcome === "already";
}

/**
 * What the runner does on `step` (ADR-0186): its browser run until one did it,
 * then its check, or for a step Crewlet reads, its identity read again; a key
 * the app holds saved; a change prepared (or a setup form's filled), then
 * approved by the person; a step in Crewlet that needs choices asked of Ask
 * Crewlet; a step the plan sees done watched. Only a step that truly needs
 * the person waits, saying why: a value only they hold, a sign-in, another
 * integration's own setup, a step at a vendor no browser here reaches.
 */
export function runnerAct(step: AssistantPlanStep, at: StepFacts): RunnerAct {
  const by = step.watch === "read" ? "read" : "check";
  switch (step.kind) {
    case "outside":
      if (at.inReach && !ranItsStep(step.run)) return { kind: "browser" };
      if (ranItsStep(step.run)) {
        if (step.watch === "read") return { kind: "confirm" };
        return { kind: "watch", by };
      }
      // A REQUIREMENT AT THE VENDOR is its own check's, as a watch is.
      if (step.watch || step.field) return { kind: "watch", by };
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
          return { kind: "watch", by: "read" };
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
      return { kind: "watch", by };
  }
  if (at.held?.where.at === "app" && at.identity !== null) {
    return { kind: "save_key", file: at.held, identity: at.identity };
  }
  // A KEY STEP WITH NO KEY HELD is the runner's until that is final, and then
  // one it says it cannot do: never the person's buttons on a running plan.
  if (at.identity !== null) {
    return at.saved || !at.listed
      ? { kind: "key_wait", identity: at.identity, saved: at.saved }
      : { kind: "key_missing", identity: at.identity };
  }
  if (step.watch) return { kind: "watch", by };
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
  if (step.kind !== "outside" || !ranItsStep(step.run) || !step.watch) return null;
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

/** What ran of one plan in this page view. */
interface Runs {
  /** A press of the person's armed the plan in this page view. */
  pressed: boolean;
  /** The revision the person's press on Let Ask Crewlet do it took, 0 before. */
  proceeded: number;
  /** The steps whose one-shot action ran since a press last asked for them. */
  ran: Set<string>;
  /**
   * The steps a press asked for: `own` where the press was on the step itself
   * (Continue, Try again, its Do it again), which no wait holds back, and
   * `later` for the steps after it, which only this view's hold does not.
   */
  asked: Map<string, "own" | "later">;
  /** The plan revision the asks were made on: a new revision forgets them. */
  revision: number;
  /** The steps made current again by anything but a press here, which wait for one. */
  held: Set<string>;
  /**
   * The steps this view saw the engine hold for the person's press: held
   * until a press on the step itself, or Let Ask Crewlet do it again, lifts it here.
   */
  marked: Set<string>;
  /** The steps last seen done, null before the plan was first seen. */
  seen: Set<string> | null;
  /** Why a step's last action did not finish, by step. */
  failed: Map<string, string>;
  /** What the runner is doing on a step now ("Saving the key"), by step. */
  busy: Map<string, string>;
}

const plans = new Map<string, Runs>();
const listeners = new Set<() => void>();
/** A count of changes, which a render reads to know to draw again. */
let version = 0;

function runsOf(plan: string): Runs {
  let r = plans.get(plan);
  if (!r) {
    r = {
      pressed: false,
      proceeded: 0,
      ran: new Set(),
      asked: new Map(),
      revision: 0,
      held: new Set(),
      marked: new Set(),
      seen: null,
      failed: new Map(),
      busy: new Map(),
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
 * The person pressed, on the steps `own` (Continue, Try again, Do it again on
 * it) and for the steps `later` (Let Ask Crewlet do it for the step under
 * way, the steps after one done again): each may act once again, an `own` step
 * whatever holds it, a `later` one unless the engine holds it for a press.
 */
export function arm(
  plan: string,
  { own = [], later = [] }: { own?: readonly string[]; later?: readonly string[] },
): void {
  const r = runsOf(plan);
  r.pressed = true;
  for (const [steps, how] of [
    [later, "later"],
    [own, "own"],
  ] as const) {
    for (const step of steps) {
      r.ran.delete(step);
      r.failed.delete(step);
      r.held.delete(step);
      forgetSaved(plan, step);
      if (how === "own") r.marked.delete(step);
      r.asked.set(step, how);
    }
  }
  changed();
}

/** The plan is at `revision`: asks made on an earlier one are forgotten. */
export function onRevision(plan: string, revision: number): void {
  const r = runsOf(plan);
  if (r.revision === revision) return;
  r.revision = revision;
  r.asked.clear();
  changed();
}

/**
 * The engine holds `steps` for the person's press: remembered here, so an
 * answer that no longer carries a mark (a move landing between two reads)
 * never lets the runner start a step the person has not pressed on.
 */
export function sawMarked(plan: string, steps: readonly string[]): void {
  const r = runsOf(plan);
  const before = r.marked.size;
  for (const step of steps) r.marked.add(step);
  if (r.marked.size !== before) changed();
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
  // A SAVED KEY'S STEP SEEN DONE is the plan's word on it: made current again
  // later, it is a new step to work.
  for (const step of now) moved = forgetSaved(plan, step) || moved;
  r.seen = now;
  if (moved || r.held.size !== held) changed();
}

/**
 * Whether `step`'s one-shot action may run now: a press armed the plan, the
 * step has not run since a press asked for it, and nothing holds it back
 * (`waits`, or a mark this view saw: the engine holds it for a press, which
 * only a press on the step itself lifts; or this view saw it made current
 * again, which any press that asked for it lifts).
 */
export function mayRun(plan: string, step: string, waits: boolean): boolean {
  const r = plans.get(plan);
  if (!r?.pressed || r.ran.has(step)) return false;
  const asked = r.asked.get(step);
  return waits || r.marked.has(step) ? asked === "own" : asked !== undefined || !r.held.has(step);
}

/** Take `step`'s one-shot action where it [mayRun]: true once until a press asks again. */
export function claim(plan: string, step: string, waits: boolean): boolean {
  if (!mayRun(plan, step, waits)) return false;
  const r = runsOf(plan);
  r.ran.add(step);
  r.asked.delete(step);
  r.failed.delete(step);
  changed();
  return true;
}

/** Say why `step`'s action did not finish; null clears it. */
export function noteFailed(plan: string, step: string, said: string | null): void {
  const r = runsOf(plan);
  if (said === null) r.failed.delete(step);
  else r.failed.set(step, said);
  changed();
}

/** Why `step`'s last action did not finish, or undefined. */
export function failedOf(plan: string, step: string): string | undefined {
  return plans.get(plan)?.failed.get(step);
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
 * How many saved keys' steps a tab remembers: far more than one plan's key
 * steps, so a step is never forgotten while its plan runs.
 */
const SAVED_MAX = 32;

/** The key steps this tab saved a key for, by [savedKey]; read from session storage once. */
let saved: Set<string> | null = null;

const savedKey = (plan: string, step: string) => `${plan}\u0000${step}`;

/** STORAGE IS UNTRUSTED INPUT: anything but a list of strings is none. */
function savedSteps(): Set<string> {
  if (saved) return saved;
  let raw: unknown = [];
  try {
    raw = JSON.parse(sessionStorage.getItem(STORAGE_KEYS.planKeysSaved) ?? "[]");
  } catch {
    raw = [];
  }
  saved = new Set(Array.isArray(raw) ? raw.filter((v): v is string => typeof v === "string") : []);
  return saved;
}

function keepSaved(steps: Set<string>): void {
  saved = new Set([...steps].slice(-SAVED_MAX));
  try {
    sessionStorage.setItem(STORAGE_KEYS.planKeysSaved, JSON.stringify([...saved]));
  } catch {
    // A blocked store: the fact lives for this page view only.
  }
}

/** Forget that `step`'s key was saved; true where it was remembered. */
function forgetSaved(plan: string, step: string): boolean {
  const steps = savedSteps();
  if (!steps.has(savedKey(plan, step))) return false;
  steps.delete(savedKey(plan, step));
  keepSaved(steps);
  return true;
}

/**
 * The runner saved `step`'s key: the step is its own until the plan reads it
 * done, across a reload of this tab.
 */
export function noteSaved(plan: string, step: string): void {
  const steps = savedSteps();
  steps.delete(savedKey(plan, step));
  steps.add(savedKey(plan, step));
  keepSaved(steps);
  changed();
}

/** Whether this tab saved `step`'s key and has not seen the step done since. */
export function savedHere(plan: string, step: string): boolean {
  return savedSteps().has(savedKey(plan, step));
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

/** Test seam: a page view no press armed, in a tab that saved no key. */
export function resetRunnerForTest(): void {
  reloadRunnerForTest();
  listeners.clear();
  version = 0;
  try {
    sessionStorage.removeItem(STORAGE_KEYS.planKeysSaved);
  } catch {
    // A blocked store holds nothing to clear.
  }
}

/** Test seam: a reload of this tab, which keeps what it saved and forgets every press. */
export function reloadRunnerForTest(): void {
  plans.clear();
  saved = null;
}
