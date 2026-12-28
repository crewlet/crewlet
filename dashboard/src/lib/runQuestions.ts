/**
 * The several questions an executor may ask at once: what a person has put to
 * each so far, the answers that makes, and those answers in words.
 *
 * APART FROM lib/runs.ts, which every page's first load carries.
 */

import { plainText } from "./markdownText.ts";
import { andList } from "./words.ts";
import type { RunAskedQuestion, RunQuestionAnswer } from "~/protocol/index.ts";

/** What a person has put to one question so far. */
export interface AnswerDraft {
  /** The options chosen, by id. */
  options: readonly string[];
  /** Whether "Something else" is, and what it says. */
  other: boolean;
  words: string;
}

/** Each question's draft, by its id; one with none is untouched. */
export type AnswerDrafts = Readonly<Record<string, AnswerDraft>>;

export const UNTOUCHED: AnswerDraft = { options: [], other: false, words: "" };

/**
 * The answers `drafts` make, as `answer_executor` takes them: one to each
 * question that was given any, its options in the order they were offered.
 */
export function answersIn(
  questions: readonly RunAskedQuestion[],
  drafts: AnswerDrafts,
): RunQuestionAnswer[] {
  return questions.flatMap((q) => {
    const draft = drafts[q.id] ?? UNTOUCHED;
    const options = q.options.map((o) => o.id).filter((id) => draft.options.includes(id));
    const words = draft.other ? draft.words.trim() : "";
    if (options.length === 0 && !words) return [];
    return [
      { question: q.id, ...(options.length > 0 ? { options } : {}), ...(words ? { words } : {}) },
    ];
  });
}

/**
 * Why `drafts` cannot be sent yet, or undefined where they can. A question left
 * alone holds nothing back, since a person answers what they can; "Something
 * else" with nothing written does, since it was chosen to say something.
 */
export function draftsHeld(
  questions: readonly RunAskedQuestion[],
  drafts: AnswerDrafts,
): string | undefined {
  const several = questions.length > 1;
  const unwritten = questions.findIndex((q) => drafts[q.id]?.other && !drafts[q.id]?.words.trim());
  if (unwritten >= 0) {
    return several
      ? `Write your answer to question ${unwritten + 1} first.`
      : "Write the answer first.";
  }
  if (answersIn(questions, drafts).length > 0) return undefined;
  return several ? "Answer a question first." : "Choose an answer first.";
}

/**
 * Which of several questions `answers` leave out, by their numbers, or undefined
 * where they leave out none, or are none: a person may send without them.
 */
export function leftOutWords(
  questions: readonly RunAskedQuestion[],
  answers: readonly RunQuestionAnswer[],
): string | undefined {
  const left = questions.flatMap((q, i) =>
    answers.some((a) => a.question === q.id) ? [] : [String(i + 1)],
  );
  if (left.length === 0 || answers.length === 0) return undefined;
  return left.length === 1
    ? `Question ${left[0]} has no answer. You can send without it.`
    : `Questions ${andList(left)} have no answer. You can send without them.`;
}

/** The options an answer chose of its question, in the order it names them. */
export function chosenOf(question: RunAskedQuestion, answer: RunQuestionAnswer | undefined) {
  return (answer?.options ?? []).flatMap((id) => {
    const option = question.options.find((o) => o.id === id);
    return option ? [{ ...option, recommended: question.recommended?.includes(id) === true }] : [];
  });
}

/**
 * Answers in a line, in the order they were asked: what was chosen of each by its
 * label, then its words. The engine's own line for one is the same
 * (`decision.Gist`).
 */
export function answersLine(
  questions: readonly RunAskedQuestion[],
  answers: readonly RunQuestionAnswer[],
): string {
  return questions
    .flatMap((q) => {
      const answer = answers.find((a) => a.question === q.id);
      if (!answer) return [];
      const labels = chosenOf(q, answer).map((o) => o.label);
      return [[labels.join(", "), plainText(answer.words ?? "")].filter(Boolean).join(": ")];
    })
    .join("; ");
}

/** How many of several questions were answered: "all 3 questions", "2 of 3 questions". */
export function answeredCount(
  questions: readonly RunAskedQuestion[],
  answers: readonly RunQuestionAnswer[],
): string {
  const all = questions.length;
  if (answers.length < all) return `${answers.length} of ${all} questions`;
  return all === 2 ? "both questions" : `all ${all} questions`;
}
