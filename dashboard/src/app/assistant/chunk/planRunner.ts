/**
 * THE PLAN RUNNER (ADR-0186): what the dashboard does by itself on a plan the
 * person started with Proceed and Let Ask Crewlet do it. On the current step
 * it starts the browser run, saves a key the app holds for an agent's
 * identity, prepares or fills a change for the person's approval, or watches
 * a step it can see done; the person approves, signs in and confirms who they
 * are. Nothing here decides a step: the engine does, and the runner only asks.
 *
 * ARMED ONLY BY THE PERSON'S OWN PRESS: each step's one-shot action runs
 * once, and again only at a press that asks for that step: Proceed or a switch
 * to Let Ask Crewlet do it (the step current then), Continue and Try again on
 * it, or Do it again on it or a step before it. So a plan read again (a focus,
 * a turn ending, a file arriving) never repeats an action, a refusal (the
 * app's question declined, a confirmation closed) parks the step with one
 * press to try again, and a step made current again by anything else (Ask
 * Crewlet's own reopen) waits for the person's Continue: the model never
 * starts a step or saves a key. What ran lives in this page view's memory: the
 * drawer closing and opening keeps it, and a reload, or another tab, starts
 * with nothing pressed, the step offering Continue.
 */

import type {
  AssistantPlanBrowserIdentity,
  AssistantPlanStep,
  AssistantPlanWatch,
} from "~/contract/assistant.ts";
import type { HandedFile } from "~/lib/desktop/handoff.ts";

/** What the runner does on a step, or null where the step is the person's own. */
export type RunnerAct =
  | { kind: "browser" }
  | {
      kind: "save_key";
      file: HandedFile;
      identity: AssistantPlanBrowserIdentity;
      /** A plan written after outside text: saved only at the person's press on the step. */
      byPress: boolean;
    }
  | { kind: "prepare" }
  | { kind: "fill" }
  | { kind: "watch"; how: AssistantPlanWatch };

/** The kinds that run once a press; a watch runs on its schedule instead. */
export type OneShot = Exclude<RunnerAct, { kind: "watch" }>;

/** What the runner knows of a step beside the step itself. */
export interface StepFacts {
  /** A goal plan's step, rather than a setup's. */
  goal: boolean;
  /** The desktop app's browser can work this step. */
  inReach: boolean;
  /** The file the app holds for this step's page, and the identity it is saved as. */
  held: HandedFile | null;
  identity: AssistantPlanBrowserIdentity | null;
  /** The plan was written after reading text from outside the company. */
  tainted: boolean;
}

/**
 * What the runner does on `step`: its browser run until one did it, a key the
 * app holds saved, a change prepared (a goal's) or filled (a setup's) when
 * none was yet, and a step the plan sees done by itself watched. A change to
 * approve, a value to paste and a step only the person's word finishes stay
 * theirs.
 */
export function runnerAct(step: AssistantPlanStep, at: StepFacts): RunnerAct | null {
  if (step.kind === "outside") {
    if (at.inReach && step.run?.outcome !== "done") return { kind: "browser" };
    return step.run?.outcome === "done" && step.watch ? { kind: "watch", how: step.watch } : null;
  }
  if (at.held?.where.at === "app" && at.identity !== null) {
    return { kind: "save_key", file: at.held, identity: at.identity, byPress: at.tainted };
  }
  if (step.kind === "change") {
    if (!at.goal) return { kind: "fill" };
    return step.change?.proposal_state === undefined ? { kind: "prepare" } : null;
  }
  if (step.watch && (step.kind === "check" || step.kind === "crewlet")) {
    return { kind: "watch", how: step.watch };
  }
  return null;
}

/**
 * How long the runner waits between two looks at a watched step: the first
 * at once, then 10 s (the engine's own gap between two checks of a step), 15
 * s, 30 s and every minute after, so a step that needs a person somewhere
 * else costs a check a minute while it waits.
 */
export const WATCH_DELAYS_MS: readonly number[] = [0, 10_000, 15_000, 30_000, 60_000];

/** The wait before look `n` of a watched step (0 is the first). */
export function watchDelay(n: number): number {
  return WATCH_DELAYS_MS[Math.min(n, WATCH_DELAYS_MS.length - 1)]!;
}

/** What ran of one plan in this page view. */
interface Runs {
  /** A press of the person's armed the plan in this page view. */
  pressed: boolean;
  /** The steps whose one-shot action ran since a press last asked for them. */
  ran: Set<string>;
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
    r = { pressed: false, ran: new Set(), failed: new Map(), busy: new Map() };
    plans.set(plan, r);
  }
  return r;
}

function changed(): void {
  version++;
  for (const listener of listeners) listener();
}

/** The person pressed, asking for `steps`: each may act once again. */
export function arm(plan: string, steps: readonly string[]): void {
  const r = runsOf(plan);
  r.pressed = true;
  for (const step of steps) {
    r.ran.delete(step);
    r.failed.delete(step);
  }
  changed();
}

/** Whether a press of the person's armed `plan` in this page view. */
export function armed(plan: string): boolean {
  return plans.get(plan)?.pressed ?? false;
}

/**
 * Take `step`'s one-shot action: true once a press armed the plan, and once
 * until a press asks for the step again.
 */
export function claim(plan: string, step: string): boolean {
  const r = plans.get(plan);
  if (!r?.pressed || r.ran.has(step)) return false;
  r.ran.add(step);
  r.failed.delete(step);
  changed();
  return true;
}

/** Whether `step`'s action ran since a press last asked for it. */
export function ranOnce(plan: string, step: string): boolean {
  return plans.get(plan)?.ran.has(step) ?? false;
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

/** Hear the runner change; returns the function that stops listening. */
export function onRunner(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** The runner's change count, for `useSyncExternalStore`. */
export function runnerVersion(): number {
  return version;
}

/** Test seam: a page view no press armed. */
export function resetRunnerForTest(): void {
  plans.clear();
  listeners.clear();
  version = 0;
}
