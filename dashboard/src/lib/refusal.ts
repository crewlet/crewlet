/**
 * What a person is told when the engine refused them — in the engine's own
 * words, written once.
 *
 * A refusal on AUTHORITY is said by `lib/access.ts`'s `needsWords`, over the
 * access the refusal itself names ([refusedGrants]): "Taking a backup needs
 * Admin access. An admin can give it to you." What the reader lacks is
 * ACCESS, and the engine's refusal names it — never a sentence naming a
 * permission typed here, which would be a second statement of the rule.
 */

import { REFUSAL_SENTENCES } from "~/contract/authority.ts";
import { ACT_ERRORS } from "~/contract/errors.ts";
import { isLogRefusal, RestError, type QueryRefusal } from "~/protocol/index.ts";
import { needsWords } from "./access.ts";
import { remedyFor } from "./authorityRemedy.ts";
import { asSentence, fmtWait } from "./format.ts";

/**
 * The one sentence for a refusal on AUTHORITY, about `what` ("Taking a
 * backup"), decided by WHAT REFUSED: a REST answer or a socket refusal.
 *
 * - The engine's 401 accepted no credential, so the repair is to sign in.
 * - A rule's refusal (`403 unauthorized` with its reason, or the socket's
 *   frame) names the access any one of which would admit the reader where
 *   access is a way past it ([needsWords]), and otherwise is the rule's own
 *   sentence ([REFUSAL_SENTENCES]), exactly as `QueryState` draws it.
 * - Any other 403 names the access it carries where that access is the way
 *   past it ([remedyFor], by the rule its `reason` names: a proof gone stale
 *   carries the access that admitted the reader), and is otherwise the
 *   engine's own sentence for its code (a seat taken away, a proof gone
 *   stale); a refusal saying nothing more is no access.
 *
 * NOT BY WHETHER IT NAMED ACCESS. A refusal naming none went to the sign-in
 * sentence, which is the 401's, so a signed-in person a rule refused was told
 * to sign in on Audit, Secrets, the backups dialog and Integrations, while
 * every other screen told the same refusal as no access.
 */
export function authorityWords(what: string, refused: RestError | QueryRefusal | null): string {
  if (refused instanceof RestError) {
    // NO REFUSAL ON AUTHORITY, a 401 or 403 the engine did not write among
    // them ([RestError.unauthorized]): said as the answer it is.
    if (!refused.unauthorized) return refusalText(refused);
    if (refused.status === 401) return SIGN_IN;
    const rule = refused.refusal;
    if (rule !== null && !isLogRefusal(rule)) return ruleWords(what, rule);
    if (remedyFor(refused.reason, refused.grants).namesAccess) {
      return needsWords(what, refused.grants);
    }
    return asSentence(refused.sentence) || NO_ACCESS;
  }
  return refused === null ? NO_ACCESS : ruleWords(what, refused);
}

/** A rule's refusal as a reader is told it: see [authorityWords]. */
function ruleWords(what: string, rule: QueryRefusal): string {
  return remedyFor(rule.reason, rule.grants).namesAccess
    ? needsWords(what, rule.grants)
    : (REFUSAL_SENTENCES[rule.reason] ?? "You can’t see this, and no access would change that.");
}

/** Nothing the engine accepted was presented. */
const SIGN_IN = "Sign in to see this.";

/** A refusal that said nothing more than that it refused. */
const NO_ACCESS = ACT_ERRORS.unauthorized;

/**
 * What a person is told when the sign-in surface refuses them — in the
 * engine's own words.
 *
 * THE ENGINE WROTE THE SENTENCE, SO THIS DOES NOT. Every refusal it answers
 * carries a `message` written for its code, and the sign-in surface is where
 * that matters most: a failed sign-in is ONE refusal, whatever went wrong, so
 * that nobody can learn from it who works here — and a screen that wrote its
 * own sentence per branch would be exactly the roster the engine refuses to
 * be. So the words are the engine's: the `detail` where it named what to
 * change (a password too short, a login somebody holds, a code that does not
 * match), the code's own sentence where it did not, and the `hint` beside
 * either.
 *
 * TWO FACTS THE BODY CANNOT CARRY are said here: a `429`'s wait is in its
 * `Retry-After`, never in its body, and a request that never reached the
 * engine has no body at all. "Try again" with no number reads as a lockout,
 * and "not accepted" about a request nobody answered is a claim nothing here
 * can make.
 *
 * NOR ARE AN ANSWER'S WORDS THE ENGINE'S WHERE IT DID NOT WRITE THE ANSWER
 * ([RestError.unanswered]): a gateway's JSON carries an `error`, a `message`
 * and a `hint` of its own. Such an answer is said as what it is
 * ([answeredInFront]).
 *
 * NOR IS A PROGRAM'S EXCEPTION THE DASHBOARD'S WORDS: anything but a
 * [RestError] is a fault of the dashboard's own (a merge or a draft that threw
 * on what it was handed, a request it could not build), whose text ("rows is
 * not iterable") is a program's. It is said as [NOT_DONE], which holds
 * whatever the fault was, and the fault itself is said where every uncaught
 * error is said, as `usePaged` says a change that threw, rather than lost. A
 * read whose own code threw comes as the [RestError] `useRest` made of it
 * ([RestError.fault]), its exception already said there, and is said the
 * same. A failure that carries a sentence of a screen's own is that screen's
 * to say (a brand save's file nothing holds, `lib/brand/draft.ts`), and an
 * answer its reader could not use is a [RestError] in the reader's words
 * (`unreadAnswer`).
 *
 * THE WAIT IS THE ONE THE SCREEN HOLDS, where it holds one: `heldSeconds`, the
 * sign-in button's, which counts the header down bounded (`throttledWaitMs`),
 * so the words and the button never name two waits. Otherwise it is the
 * header's as named, unbounded, since nothing is held to it and the engine's
 * own waits run past any bound (an upload's hold lapses after a day).
 */
export function refusalText(err: unknown, heldSeconds?: number): string {
  if (!(err instanceof RestError)) {
    setTimeout(() => {
      throw err;
    });
    return NOT_DONE;
  }
  // A FAULT, NO ANSWER: nothing here knows what came back or who wrote it.
  if (err.fault) return NOT_DONE;
  if (err.status === 0) {
    // NOT "refused": nothing answered, so nothing here knows what the engine
    // did — and every gesture on the sign-in surface is safe to send again.
    return `No answer came back from the engine. ${asSentence(err.detail)}`.trim();
  }
  // NOT THE ENGINE'S ANSWER: what it is, never the body's words or hint.
  const parts = err.unanswered
    ? [answeredInFront(err.status, err.unread, err.detail)]
    : [asSentence(engineWords(err))];
  if (!err.unanswered && err.hint) parts.push(asSentence(err.hint));
  // THE WAIT AS A TIME TO PLAN BY ("in 22h 33m"), never a count of seconds:
  // the one the screen holds where it holds one, else the header's.
  if (heldSeconds !== undefined) {
    parts.push(`Try again ${fmtWait(heldSeconds)}.`);
  } else if (err.status === 429 && err.retryAfterSeconds !== null) {
    parts.push(`Try again ${fmtWait(err.retryAfterSeconds)}.`);
  }
  return parts.join(" ");
}

/**
 * What a person is told of a fault of the dashboard's own ([refusalText]): a
 * sentence that holds whatever threw, since nothing here knows more of it
 * that a person can act on.
 */
export const NOT_DONE = "This could not be done.";

/**
 * What the engine said in an answer it wrote, without its hint: its detail
 * where it named one, else its sentence for the code, else the dashboard's
 * words for a code it wrote no sentence for. NEVER THE BARE CODE, which
 * `RestError.message` falls back to: a screen that drew it said "unavailable"
 * or "seat_unavailable" as a person's words. For an answer the engine did not
 * write ([RestError.unanswered]) say [refusalText]'s words instead.
 */
export function engineWords(err: RestError): string {
  return err.detail || err.sentence || codeWords(err.code);
}

/**
 * The dashboard's words for a code the engine wrote no words for: the code
 * named in a sentence, never standing in for one ([engineWords]).
 */
export function codeWords(code: string): string {
  return `The engine refused this (${code}).`;
}

/**
 * What an answer of `status` the engine did not write is said as: who
 * answered, the one thing it says, since it says nothing of what the engine
 * did ([RestError.unanswered]); or, where the reader could not read it
 * (`unread`, [RestError.unread]), `detail`, the reader's own sentence
 * (`readRefusal`'s), which says what came back, a success it could not read
 * among them, and claims who answered only where that is known: under the
 * engine's mark, that it came back but could not be read. Never `detail`
 * otherwise: whatever a body names, its words are a gateway's. Something in
 * front of the engine answered only without its mark: the reader reads any
 * body under the mark that names no code as one it could not read.
 */
export function answeredInFront(status: number, unread: boolean, detail: string): string {
  return (unread && asSentence(detail)) || `Something in front of the engine answered ${status}.`;
}
