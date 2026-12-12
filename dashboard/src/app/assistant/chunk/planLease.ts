/**
 * THE RUNNER'S CLAIM ON A STEP (ADR-0186): before the plan runner takes a
 * step's one-shot act, it claims that act on the plan, and the engine grants
 * each round of a step to one tab, and each act in it once, until the
 * person's own press on the step asks for it again. So of every page view the
 * person's recorded choice arms (a reload, another tab), one takes a round's
 * act, once, whatever act another view would pick there. A claim names the
 * tab that took it, for this tab's words alone: whichever tab took it, it
 * stands, and a claim grants nothing a press did not. The check before a
 * step's run takes none: it reads the step as the person and starts nothing,
 * so a check from two views is harmless, and the run it lets start is claimed.
 *
 * AN ANSWER STILL OPEN IS NO REFUSAL: a question the engine turned away
 * because the conversation's answer was still running never started, so its
 * claim is handed back and the act is taken again once no answer is open.
 * Turned away twice in a row with no answer in view, it waits for Try again.
 * A claim taken for a card no longer drawn is handed back too, and its act
 * taken again in whichever card draws the step next.
 */

import type {
  AssistantPlanAct,
  AssistantPlanClaim,
  AssistantPlanStep,
} from "~/contract/assistant.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";
import { roundOf, type OneShot } from "./planRunner.ts";

/** A one-shot act the runner claims on the plan before it takes it. */
export type LeasedAct = Exclude<OneShot, { kind: "check" }>;

/** Whether `act` takes a claim: every one-shot but the check before a run. */
export function isLeased(act: OneShot): act is LeasedAct {
  return act.kind !== "check";
}

/** The engine's name for a one-shot act: an ask names what it asks about. */
export function planActOf(act: LeasedAct): AssistantPlanAct {
  return act.kind === "ask" ? (act.about ?? "ask") : act.kind;
}

/**
 * The runner's round for `act` ([claim] in `planRunner.ts`): its act and its
 * round, as the engine keys a claim, so two acts after one run are two; the
 * check before a run, which takes no claim, by its round alone ([roundOf]),
 * the one [claim] keeps the press's ask through for the run the check lets
 * start.
 */
export function leaseRound(act: OneShot): string {
  return isLeased(act) ? `${planActOf(act)}\u0000${roundOf(act)}` : roundOf(act);
}

/** The claim this tab takes for `act`. */
export function claimOf(act: LeasedAct): AssistantPlanClaim {
  const round = roundOf(act);
  return { act: planActOf(act), ...(round === "" ? {} : { round }), tab: tabId() };
}

/** Whether `step` records `act` taken in its round, from any tab; never an act no claim takes. */
export function claimedOn(step: AssistantPlanStep, act: OneShot): boolean {
  const c = step.claim;
  return (
    isLeased(act) && c !== undefined && c.act === planActOf(act) && (c.round ?? "") === roundOf(act)
  );
}

/** Whether another tab took `step`'s claim. */
export function claimedElsewhere(step: AssistantPlanStep): boolean {
  return step.claim !== undefined && step.claim.tab !== tabId();
}

/** A tab id as this module mints one. */
const TAB_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

let tab: string | null = null;

/** This tab's id: minted once, and kept across a reload of the tab. */
export function tabId(): string {
  if (tab !== null) return tab;
  let kept: string | null = null;
  try {
    kept = sessionStorage.getItem(STORAGE_KEYS.planTab);
  } catch {
    kept = null;
  }
  // STORAGE IS UNTRUSTED INPUT: anything but an id this module minted is none.
  tab = kept !== null && TAB_ID.test(kept) ? kept : crypto.randomUUID();
  try {
    sessionStorage.setItem(STORAGE_KEYS.planTab, tab);
  } catch {
    // A blocked store: the id lives for this page view only.
  }
  return tab;
}

/** How many times each step's act was turned away with no answer in view, by plan and step. */
const unseen = new Map<string, number>();
/**
 * Each step's acts handed back, by plan and step: how many (a new count is a
 * new try), and the newest plan version a hand-back left, holding no claim.
 */
const handed = new Map<string, { n: number; version: number }>();

const stepKey = (plan: string, step: string) => `${plan}\u0000${step}`;

/**
 * The engine turned `step`'s act away for an answer still running: true where
 * it is to be taken again (an answer is in view, or this is the first time
 * none was), false where none was in view twice in a row.
 */
export function turnedAway(plan: string, step: string, answerInView: boolean): boolean {
  const key = stepKey(plan, step);
  if (answerInView) {
    unseen.delete(key);
    return true;
  }
  const n = (unseen.get(key) ?? 0) + 1;
  unseen.set(key, n);
  return n < 2;
}

/**
 * `step`'s act was handed back, the plan at `version` holding no claim of it:
 * the runner takes it again as a new try.
 */
export function handedBack(plan: string, step: string, version: number): void {
  const key = stepKey(plan, step);
  const was = handed.get(key);
  handed.set(key, { n: (was?.n ?? 0) + 1, version: Math.max(version, was?.version ?? 0) });
}

/** How many times `step`'s act was handed back in this page view. */
export function handBacks(plan: string, step: string): number {
  return handed.get(stepKey(plan, step))?.n ?? 0;
}

/**
 * Whether this view handed `step`'s act back since the plan at `version`: a
 * claim of it that plan draws is gone, though no card drew the release (a
 * card no longer drawn sent it), and the act is the runner's to take again.
 */
export function handedBackSince(plan: string, step: string, version: number): boolean {
  return (handed.get(stepKey(plan, step))?.version ?? -1) > version;
}

/** `step`'s act started, or a press asked for it again: its count of refusals starts over. */
export function startedOver(plan: string, step: string): void {
  unseen.delete(stepKey(plan, step));
}

/** Test seam: a page view that minted no id and handed nothing back, in a tab that kept none. */
export function resetLeaseForTest(): void {
  tab = null;
  unseen.clear();
  handed.clear();
  try {
    sessionStorage.removeItem(STORAGE_KEYS.planTab);
  } catch {
    // A blocked store holds nothing to clear.
  }
}

/** Test seam: a reload of this tab, which keeps its id and forgets what it handed back. */
export function reloadLeaseForTest(): void {
  tab = null;
  unseen.clear();
  handed.clear();
}
