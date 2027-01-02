/** How an answer is said where the controls that gave it were. */

import type { ReactNode } from "react";
import { ReadingPaneQuote } from "@crewlethq/ui";
import type { RunAnswer } from "~/components/answers.tsx";
import { answeredCount } from "~/lib/runQuestions.ts";
import { fmtCivilDay } from "~/lib/format.ts";
import { CHECKED_WORDS, renderQuoted } from "~/lib/markdown.ts";
import { Said } from "~/components/Said.tsx";
import type { RunAskedQuestion, RunQuestionAnswer } from "~/protocol/index.ts";
import { type AnswerWords, questionsWords } from "../model.ts";

/** What an outcome line says of an answer, and what stands under it. */
export interface Outcome {
  line: ReactNode;
  under: ReactNode;
}

/**
 * The words written in an answer, read by the conversation's rule
 * (`CHECKED_WORDS`): quoted in the line where they are one paragraph, and as
 * a quote under it where they are more, since the line is a paragraph and
 * holds no list.
 */
function writtenOutcome(text: string): Outcome {
  const quoted = renderQuoted(text, CHECKED_WORDS);
  return "inline" in quoted
    ? { line: <Said quoted={quoted} />, under: null }
    : { line: null, under: <ReadingPaneQuote>{quoted.blocks}</ReadingPaneQuote> };
}

/** What an answer says, after the words that open its line: what was chosen, then what was written. */
export function saidOutcome(words: AnswerWords): Outcome {
  const choice = words.kind === "choice";
  const written = choice ? words.note : words.said;
  const outcome = written ? writtenOutcome(written) : null;
  return {
    line: (
      <>
        {choice && (
          <>
            {" "}
            <strong>{words.said}</strong>
            {words.recommended && " (Recommended)"}
            {outcome && " and wrote"}
          </>
        )}
        {words.kind === "withdrawn" && outcome && ":"}
        {outcome?.line}
      </>
    ),
    under: outcome?.under ?? null,
  };
}

/**
 * The same of an executor's questions: how many of several were answered, each read
 * back above the line ([AnsweredQuestions]), or what one alone was given.
 */
export function questionsOutcome(
  questions: readonly RunAskedQuestion[],
  answers: readonly RunQuestionAnswer[],
): Outcome {
  return questions.length > 1
    ? { line: ` ${answeredCount(questions, answers)}`, under: null }
    : saidOutcome(questionsWords("", questions, answers));
}

/**
 * "Answered Exact search (Recommended)", where the controls that answered it
 * were: an ask's, or an executor's once it took the answer.
 */
export function answeredWith(answer: RunAnswer): Outcome {
  if (answer.kind === "answers") {
    const outcome = questionsOutcome(answer.questions, answer.answers);
    return { line: <>Answered{outcome.line}</>, under: outcome.under };
  }
  if (answer.kind === "later") {
    return {
      line: (
        <>
          Put off until <strong>{fmtCivilDay(answer.until)}</strong>
          {answer.reason && `: ${answer.reason}`}
        </>
      ),
      under: null,
    };
  }
  if (answer.kind === "choice") {
    return {
      line: (
        <>
          Answered <strong>{answer.label}</strong>
          {answer.recommended && " (Recommended)"}
        </>
      ),
      under: null,
    };
  }
  const written = writtenOutcome(answer.text);
  return { line: <>Answered{written.line}</>, under: written.under };
}
