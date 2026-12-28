/**
 * What a person's control of a seat's browser is called in its panel: who has
 * the browser, what a take costs, how control ended, what became of the note a
 * hand-back carried, and the lines the panel says beside a hold.
 *
 * `Record`s over the contract's lists, so an end or a fate the engine adds is
 * a type error here rather than an end drawn with no words; an end this build
 * does not know is said as one it cannot tell, never as another. Every figure
 * is read off the take's `202`, and no instant is worded.
 *
 * The sentences that say whose browser it is name the seat; every other says
 * "the agent", so the seat's name is read where it tells something.
 */

import {
  BROWSER_NOTE_MAX_CHARS,
  type BROWSER_CONTROL_ENDS,
  type BROWSER_HAND_BACK_RESULTS,
  type BROWSER_NOTE_DELIVERIES,
} from "~/contract/browser.ts";
import { DICTATION_OPEN } from "~/lib/dictation/source.ts";
import { fmtSetting, plural, possessive } from "~/lib/format.ts";
import type { BrowserControl, BrowserControlTaken } from "~/protocol/types.ts";

/**
 * A sentence with the names in it marked: Crewlet's words, and what a person
 * or a seat is called, which somebody chose and whose direction its drawing
 * isolates (`Said.tsx`).
 */
export type Sentence = readonly (string | { readonly name: string })[];

/** sentence as text, for a live region and a label. */
export function plain(sentence: Sentence): string {
  return sentence.map((part) => (typeof part === "string" ? part : part.name)).join("");
}

/** What each press of the controls is called. */
export const CONTROL_ACTIONS = {
  take: "Take control",
  cancel: "Cancel",
  handBack: "Hand back",
  letGo: "Let go",
  keep: "Keep control",
} as const;

/** Whose browser it is, in a sentence: "Ada's", or "the agent's" where the page names no seat. */
function whose(agent: string): Sentence {
  return agent ? [{ name: agent }, possessive(agent).slice(agent.length)] : ["the agent's"];
}

/** The seat as a sentence opens with it. */
function seat(agent: string): Sentence[number] {
  return agent ? { name: agent } : "The agent";
}

/** The controls as a group is named. */
export function controlsLabel(agent: string): string {
  return plain(["Control of ", ...whose(agent), " browser"]);
}

/** Nobody controls it: the agent has it. */
export function agentHasWords(agent: string): Sentence {
  return [seat(agent), " has control of its browser."];
}

/** A hold of this page's over, the view not yet saying the agent has it back. */
export function returningWords(agent: string): Sentence {
  return [seat(agent), " gets its browser back in a moment."];
}

/** A person other than the reader holds it, or has asked for it. */
export function holderWords(name: string, phase: BrowserControl["phase"]): Sentence {
  const doing = phase === "held" ? "is controlling" : "is taking control of";
  return [{ name }, ` ${doing} this browser.`];
}

/** The reader holds it under another take, in the engine's words for a take so refused. */
export const ELSEWHERE_WORDS = "You already control this browser, from another tab or session.";

/** The reader's take, asked and not yet held. */
export function takingWords(agent: string): Sentence {
  return ["You are taking control of ", ...whose(agent), " browser."];
}

/** The reader holds it. */
export function controllingWords(agent: string): Sentence {
  return ["You are controlling ", ...whose(agent), " browser."];
}

/** The reader's hold lives, the view no longer showing the box holding the agent off. */
export function interruptedWords(agent: string): Sentence {
  return ["Your control of ", ...whose(agent), " browser is interrupted."];
}

/**
 * The most of who else watches that are named; the rest are counted. Three, as
 * many as a glance takes in: the line stands under who has the browser, and a
 * count says a crowd better than a list of it.
 */
const WATCHERS_NAMED = 3;

/**
 * Who else watches, by name, the rest counted with those the engine counted
 * rather than named, or null for nobody: joined as `lib/format.ts`' `listed`
 * joins names.
 */
export function watchersWords(names: readonly string[], more: number): Sentence | null {
  const rest = Math.max(0, names.length - WATCHERS_NAMED) + more;
  const parts: Sentence = [
    ...names.slice(0, WATCHERS_NAMED).map((name) => ({ name })),
    ...(rest === 0 ? [] : [names.length === 0 ? plural(rest, "person", "people") : `${rest} more`]),
  ];
  if (parts.length === 0) return null;
  const and = parts.length === 2 ? " and " : ", and ";
  return [
    "Also watching: ",
    ...parts.flatMap((part, i) => (i === 0 ? [part] : [i === parts.length - 1 ? and : ", ", part])),
  ];
}

/** What the warning before a take asks. */
export function takeTitle(agent: string): Sentence {
  return ["Take control of ", ...whose(agent), " browser?"];
}

/**
 * What a person must know before a take, each led by what a glance must catch:
 * that the agent reads what they type, whose clicks theirs are, and what the
 * agent does meanwhile, `unconnected` where its job's browser connection is not
 * open. One opened later is held off as well, so neither says the agent may use
 * the browser beside the person. What is held off is the agent's browser
 * calls, not its box, whose shell still reaches the browser
 * (docs/concepts/code-sandbox.md, "A claim, not a boundary").
 */
export const TAKE_WARNING = {
  typed: {
    lead: "The agent can read everything you type in it.",
    rest: "Never type a password, a code, card details or your Crewlet credentials.",
  },
  clicked: {
    lead: "Whatever you click is done as the company,",
    rest: "on a page the agent chose.",
  },
  waits: "The agent's browser calls are refused meanwhile, and it is told when you are done.",
  unconnected:
    "The agent is not connected to it right now. If it connects meanwhile, its browser calls are refused until you are done.",
} as const;

/**
 * Why Take is held, the first that holds in this order: the reader's session
 * is a token's or a service account's (`yourself`), or the engine says they may
 * not take it (`refused`); somebody else's hold is in the way (`theirs`, or
 * `taken` once the warning is open), or the reader's own from another tab
 * (`yours`), or one of this page's the view has yet to see let go
 * (`returning`); or its picture is not live here (`unseen`).
 */
export const TAKE_HELD = {
  yourself: "Sign in as yourself to take control.",
  refused: "You cannot take control of this browser now.",
  theirs: "You can take control once they are done.",
  taken: "The browser was taken before you confirmed.",
  yours: "Hand it back there to take control here.",
  returning: "You can take control again in a moment.",
  unseen: "You can take control once its picture is live here.",
} as const;

/** The take asked, its answer not yet here. */
export const ASKED_WORDS = "Asking for the browser";

/** The take answered, the box not yet holding the agent off. */
export const WAITING_WORDS = "Waiting for the agent's current action to end";

/** What ends that wait, its figure the take's answer's. */
export function waitLimitWords(taken: BrowserControlTaken): string {
  return `An action still running after ${spoken(taken.arm_limit_ms)} is stopped.`;
}

/** What a hold does to the agent, said only while its box holds it off. */
export const HELD_WORDS = "The agent's browser calls are refused until you are done.";

/** What tells a hold's two ways out apart. */
export const WAYS_OUT_WORDS = "Hand it back to say how it went, or let go to say nothing.";

/**
 * That leaving the screen lets go too, saying nothing: the last panel showing
 * the browser going ends the hold (`store.ts`), and drops a note not yet
 * handed back, which the form says beside it.
 */
export const LEAVING_WORDS = "Leaving this screen lets go.";
export const LEAVING_NOTE_WORDS =
  "Leaving this screen before you hand it back lets go without your note.";

/**
 * A hold whose picture is not shown: `press` is what the panel calls showing
 * it again, or null where the panel draws nothing that does and keeps the hold.
 * Neither names Let go, which the hand-back's open form does not offer.
 */
export const UNSEEN_TITLE = "You cannot see the browser here";
export function unseenWords(press: string | null): string {
  return press === null
    ? "You can still hand it back from here."
    : `Press ${press} to see it again, or hand it back.`;
}

/** What the hand-back's form asks first, and each answer. */
export const RESULT_QUESTION = "Did you do what you took it for?";
export const RESULT_WORDS: Record<(typeof BROWSER_HAND_BACK_RESULTS)[number], string> = {
  done: "Done",
  couldnt: "Couldn't",
};

/** The form's title. */
export function handBackTitle(agent: string): Sentence {
  return ["Hand ", ...whose(agent), " browser back"];
}

/**
 * The note a hand-back carries, and what keeps it: the hold's record on the
 * turn's trace, which administrators read, and the agent's session, since the
 * agent is shown it, which the seat, its leads and administrators read where
 * the company keeps sessions (docs/concepts/code-sandbox.md).
 */
export const NOTE_LABEL = "What should the agent know?";
export const NOTE_HELPER =
  "The agent is shown it. The turn's trace keeps it, and so does the agent's session where your company keeps sessions.";

/**
 * Why a hand-back is held: words still being dictated into the note, which
 * it would leave out, no answer chosen, or a note past the contract's bound.
 */
export const HAND_BACK_HELD = {
  dictating: DICTATION_OPEN,
  unanswered: "Choose Done or Couldn't first.",
  long: `Shorten the note to ${BROWSER_NOTE_MAX_CHARS} characters.`,
} as const;

/** The hand-back asked, its answer not yet here. */
export const HANDING_WORDS = "Handing the browser back.";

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
 * A note that did not reach the agent, or may not have, in a title: what the
 * person must know first of an end that says more than how it ended.
 */
const NOTE_TITLES: Partial<Record<NoteFate, string>> = {
  undelivered: "The agent did not get your note",
  not_delivered: "The agent did not get your note",
  shown_to_nobody: "The agent did not get your note",
  unknown: "The agent may not have your note",
};

/** An end as a notice heads it, or undefined for one said in a sentence of its own. */
export function endedTitle(end: ControlEnd, note: NoteFate | null): string | undefined {
  if (end === "missed") return "You did not get control";
  return note === null ? undefined : NOTE_TITLES[note];
}

/**
 * What a note kept on the page is, as its label says it: handed back and lost
 * (`lost`) or perhaps lost (`unknown`), or written and never sent (`unsent`).
 */
export const NOTE_KEPT = {
  lost: "Your note, which the agent did not get",
  unknown: "Your note, which the agent may not have",
  unsent: "Your note, not sent",
} as const;

/** That the next hand-back's form opens with a kept note: the one, or of two the newer. */
export const KEPT_NEXT = {
  it: "The next Hand back starts with it.",
  unsent: "The next Hand back starts with the one not sent.",
} as const;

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
 * kept or paused, a seat moving, or a node that cannot read the hold. The
 * hold lives while it is renewed, so nothing says whether it is the person's.
 */
export const SUSPENDED_WORDS =
  "The agent's box no longer says it holds the agent off, so the agent may be using its browser.";

/**
 * Still taking past the arming notice: the box should have stopped the agent's
 * call by now, and only the person can choose between waiting and Cancel.
 */
export const ARMING_TITLE = "This is taking longer than it should";
export const ARMING_WORDS =
  "The agent's box has not yet said it holds the agent off. Keep waiting, or cancel.";

/**
 * The idle warning: its first figure the take's answer's, and how long is
 * left, `leftMs`, said down to the minute, which a deadline is safest said
 * short of; where handing it back is all that is left to do, `handing` (its
 * form open, or a box that plays no input), to do so before then.
 * Not `lib/ago.ts`' words, which round and call an instant past "just now":
 * the end is heard up to a renewal after it, so the warning can stand past it.
 */
export const IDLE_TITLE = "Are you still using it?";
export function idleWords(taken: BrowserControlTaken, leftMs: number, handing: boolean): string {
  const left =
    leftMs < 60_000 ? "less than a minute" : spoken(Math.floor(leftMs / 60_000) * 60_000);
  const then = handing ? ": hand it back before then." : " unless you do.";
  return `You have not used the browser for ${spoken(taken.idle_warn_ms)}. Control ends in ${left}${then}`;
}

/** The browser restarted under a hold: input that had not reached it is gone. */
export const RESTARTED_WORDS =
  "The agent's browser restarted. Do again whatever had not reached it.";
