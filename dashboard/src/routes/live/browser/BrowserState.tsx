/**
 * The Browser property of a run's box card: whether its job's browser is
 * ready, and, for a reader of the run's body, what state it is in, in words a
 * person acts on.
 *
 * A reader the run's body is withheld from reads the row's own word, `ready` or
 * `withheld`, and nothing is asked for them: why a browser was withheld and
 * what its box claims are the seat's leads' (`executor_browser`, decided as a
 * watch of the browser is). Every other reader is handed the box card's one
 * answer to that question, so the card and whatever draws the browser beside
 * it read one answer, never two that could disagree. An answer, or a row's
 * word, holding a value this build has no words for is never worded as one it
 * has: the row says it cannot say more (`protocol/browserAnswer.ts`).
 */

import { readableAnswer, readableVerdict } from "~/protocol/browserAnswer.ts";
import type { ExecutorBrowserAnswer, ExecutorRow } from "~/protocol/index.ts";
import {
  CAUSE_WORDS,
  CLAIM_WORDS,
  OUTCOME_WORDS,
  READY_UNSUPERVISED,
  REASON_CLAUSES,
  RUN_STATE_WORDS,
  UNREADABLE_ANSWER,
  chromiumWords,
  silentHolderWords,
} from "./words.ts";

/** The row's word for a job's browser, as the executors board says it. */
export type BrowserRowState = NonNullable<ExecutorRow["browser"]>;

/**
 * What the Browser property says: the row's word until an answer is handed
 * over, and from a readable answer its outcome in words, a ready browser's
 * Chromium and what its box claims of it, or a withheld one's rule and what to
 * change. An answer it cannot read is the row's word and [UNREADABLE_ANSWER].
 */
export function browserWords(row: BrowserRowState, state: ExecutorBrowserAnswer | null): string {
  if (state && readableAnswer(state)) return answerWords(state);
  const word = readableVerdict(row) ? OUTCOME_WORDS[row] : "";
  if (!state && word) return word;
  return word ? `${word}. ${UNREADABLE_ANSWER}` : UNREADABLE_ANSWER;
}

/** A readable answer in words: every closed value in it is on its list. */
function answerWords(state: ExecutorBrowserAnswer): string {
  const b = state.browser;
  switch (state.outcome) {
    case "withheld": {
      if (!b?.reason) return OUTCOME_WORDS.withheld;
      const cause = b.cause ? CAUSE_WORDS[b.cause] : "";
      return [
        `${OUTCOME_WORDS.withheld}. This box cannot run the agent's browser: ${REASON_CLAUSES[b.reason]}.`,
        cause,
      ]
        .filter(Boolean)
        .join(" ");
    }
    case "ready": {
      const lead =
        state.checkin?.supervisor === "absent"
          ? READY_UNSUPERVISED
          : state.running && RUN_STATE_WORDS[state.running]
            ? `${OUTCOME_WORDS.ready}, ${RUN_STATE_WORDS[state.running]}`
            : OUTCOME_WORDS.ready;
      return withClaims(lead, b);
    }
    case "live_view_unavailable":
      return withClaims(`${OUTCOME_WORDS.live_view_unavailable} below Chromium ${state.floor}`, b);
    case "owner_silent":
      return state.node ? silentHolderWords(state.node) : OUTCOME_WORDS.owner_silent;
  }
  return OUTCOME_WORDS[state.outcome];
}

/** lead, then a ready browser's Chromium and every claim its box makes of it. */
function withClaims(lead: string, b: ExecutorBrowserAnswer["browser"]): string {
  if (!b?.chromium) return lead;
  const claims = [
    b.build === "untested" ? CLAIM_WORDS.untested : "",
    b.sandbox === "waived" ? CLAIM_WORDS.waived : "",
    b.outdated ? CLAIM_WORDS.outdated : "",
  ].filter(Boolean);
  return `${lead} · ${[chromiumWords(b.chromium), ...claims].join(", ")}`;
}

/** The Browser property's value: [browserWords], as the box card draws it. */
export function BrowserState({
  row,
  state,
}: {
  row: BrowserRowState;
  /** The box card's answer to `executor_browser`, null where none was asked or
   *  none has come yet. */
  state: ExecutorBrowserAnswer | null;
}) {
  return <span>{browserWords(row, state)}</span>;
}
