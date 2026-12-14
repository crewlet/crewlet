/**
 * What a person's control of a seat's browser is called in its panel: how it
 * ended, what became of the note a hand-back carried, and the lines the panel
 * says beside a hold.
 *
 * `Record`s over the contract's lists, so an end or a fate the engine adds is
 * a type error here rather than an end drawn with no words; an end this build
 * does not know is said as one it cannot tell, never as another. Every figure
 * is read off the take's `202`, and no instant is worded.
 */

import type { BROWSER_CONTROL_ENDS, BROWSER_NOTE_DELIVERIES } from "~/contract/browser.ts";
import { fmtSetting } from "~/lib/format.ts";
import type { BrowserControlTaken } from "~/protocol/types.ts";

/**
 * How a person's control ended: an end the engine names, or one the control
 * store reads off another answer: `unheld`, a `control_not_held` naming no
 * end, the session holding no hold of that epoch; `unknown`, one naming an
 * end this build does not know, or a refusal it has no end for;
 * `signed_out`, the engine's `401`; and `missed`, a take asked again refused
 * `control_not_held`, the hold the engine marked answered for it ended before
 * this page heard its `202`.
 */
export type ControlEnd =
  (typeof BROWSER_CONTROL_ENDS)[number] | "unheld" | "unknown" | "signed_out" | "missed";

/**
 * What became of a hand-back's note: what its `200` says, or what the store
 * reads off a refusal: `not_delivered`, the hand-back refused because the hold
 * was over or the person signed out, and `shown_to_nobody`, refused `403`,
 * the hold ended `revoked`. A hand-back with no note has `none` whatever it
 * was answered.
 */
export type NoteFate =
  (typeof BROWSER_NOTE_DELIVERIES)[number] | "not_delivered" | "shown_to_nobody";

/**
 * Each end, as the person is told it. `lapsed` names no cause: a page gone
 * quiet and an engine that heard each renewal and could not keep it end the
 * same. `job_ended` names a park, which ends a hold as the job's end does;
 * `unheld` names a newer session, the usual cause, which a step-up starts and
 * which holds none of the old one's control. `missed` and `signed_out` end a
 * take this page may never have heard answered, so neither says the person
 * had control. `idle` is worded with its figure where the take's answer gives
 * it ([endedWords]).
 */
export const END_WORDS: Record<ControlEnd, string> = {
  released: "You let go of the browser.",
  handed_back: "You handed the browser back.",
  lapsed: "Control ended: it could not be renewed in time.",
  idle: "Control ended: you stopped using the browser.",
  job_ended: "Control ended: the agent's job ended, or paused to wait for an answer.",
  revoked: "Control ended: you may no longer control this browser.",
  unheld:
    "You no longer control this browser: confirming your password, in this tab or another, starts a new session, and control does not carry over to it.",
  unknown: "You no longer control this browser.",
  signed_out: "You were signed out, so you do not control this browser.",
  missed:
    "The browser was held for your take, but that hold ended before this page heard of it. Take the browser again to control it.",
};

/** What became of a hand-back's note, said after its end; nothing for none. */
export const NOTE_WORDS: Record<NoteFate, string> = {
  delivered: "The agent is shown your note when it next uses its browser.",
  undelivered:
    "Your note was lost: nobody holding the agent's seat carried out the hand-back in time, so Crewlet handed the browser back without it.",
  unknown: "Crewlet cannot tell whether your note reached the agent.",
  none: "",
  not_delivered: "Your note was not delivered.",
  shown_to_nobody: "Your note was shown to nobody.",
};

/**
 * How control ended, and what became of a hand-back's note where there was
 * one, `idle` with the limit the take's answer gave.
 */
export function endedWords(
  end: ControlEnd,
  note: NoteFate | null,
  taken: BrowserControlTaken | null,
): string {
  const how =
    end === "idle" && taken
      ? `Control ended: you had not used the browser for ${spoken(taken.idle_limit_ms)}.`
      : END_WORDS[end];
  const fate = note === null ? "" : NOTE_WORDS[note];
  return fate ? `${how} ${fate}` : how;
}

/** One of a unit, said as the warning's words say it: "Control ends in a minute". */
const ONE_UNIT: Readonly<Record<number, string>> = {
  60: "a minute",
  3_600: "an hour",
  86_400: "a day",
};

/** A figure off the take's answer, in ms, as a setting is said: "4 minutes", "a minute". */
function spoken(ms: number): string {
  const seconds = Math.round(ms / 1000);
  return ONE_UNIT[seconds] ?? fmtSetting(seconds);
}

/**
 * Held, while the view no longer shows the box holding the agent off: a box
 * kept or paused, or a seat moving. The hold lives while it is renewed.
 */
export const SUSPENDED_WORDS =
  "You still control this browser, but the agent's box is not holding it for you right now. It does again once it can.";

/** Still taking past the arming notice: the box should have stopped the agent's call by now. */
export const ARMING_WORDS =
  "This is taking longer than it should: the agent's box has not yet said it holds the agent off.";

/** The idle warning, both its figures the take's answer's. */
export function idleWords(taken: BrowserControlTaken): string {
  const left = spoken(taken.idle_limit_ms - taken.idle_warn_ms);
  return `You have not used the browser for ${spoken(taken.idle_warn_ms)}. Control ends in ${left} unless you do.`;
}

/** The browser restarted under a hold: input that had not reached it is gone. */
export const RESTARTED_WORDS =
  "The agent's browser restarted. Do again whatever had not reached it.";
