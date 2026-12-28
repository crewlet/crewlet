/**
 * Several questions an executor asks at once, answered together with one send,
 * and the same questions once they are answered.
 *
 * A QUESTION THAT TAKES ONE OPTION is a list to choose from, and one that takes
 * several is boxes to tick. Each ends in "Something else", whose words stand in
 * for the one option, or beside those ticked.
 *
 * NO ANSWER IS CHOSEN FOR THE PERSON, a recommended one included: the executor
 * acts on it, and one already chosen would be sent by somebody who never read its
 * question.
 *
 * ONE COPY for the Inbox's pane and the dialog a row opens. The send is the
 * caller's ([useQuestionsDraft] says what it sends and why it waits), since each
 * has its own place for it.
 */

import { useState } from "react";
import {
  Checkbox,
  ChoiceList,
  Composer,
  FormField,
  FormSection,
  List,
  ListItem,
  Stack,
  Text,
  type DictationSource,
} from "@crewlethq/ui";
import { DICTATION_OPEN, useDictationBox } from "~/lib/dictation/source.ts";
import { CHECKED_WORDS, renderQuoted, renderTokens } from "~/lib/markdown.ts";
import {
  answersIn,
  chosenOf,
  draftsHeld,
  leftOutWords,
  UNTOUCHED,
  type AnswerDraft,
  type AnswerDrafts,
} from "~/lib/runQuestions.ts";
import type { RunAskedQuestion, RunQuestionAnswer } from "~/protocol/index.ts";
import { Said } from "./Said.tsx";

/** The value "Something else" has in a question's list of options. */
const OTHER = "\u0000other";

/** The longest a question's own words run: a direction for the executor, as an ask's reply is. */
const WORDS_MAX = 2000;

/** What a person has put to an executor's questions so far. */
export interface QuestionsDraft {
  drafts: AnswerDrafts;
  change: (question: string, draft: AnswerDraft) => void;
  dictation: DictationSource;
  /** What a send would answer now. */
  answers: RunQuestionAnswer[];
  /** Why it cannot be sent yet, or undefined where it can. */
  held: string | undefined;
}

/**
 * The draft of the answers to `questions`.
 *
 * KEPT WITH THE QUESTIONS IT ANSWERS: an executor that moves on to others numbers
 * them and their options the same way, and a choice carried over by its number
 * would answer one the person never read.
 */
export function useQuestionsDraft(questions: readonly RunAskedQuestion[]): QuestionsDraft {
  const asked = JSON.stringify(questions);
  const [kept, setKept] = useState<{ asked: string; drafts: AnswerDrafts }>({ asked, drafts: {} });
  const drafts = kept.asked === asked ? kept.drafts : {};
  // ONE DICTATION RUNS AT A TIME on a page, so one box stands for every field.
  const { dictation, refusal } = useDictationBox();
  return {
    drafts,
    change: (question, draft) =>
      setKept((was) => ({
        asked,
        drafts: { ...(was.asked === asked ? was.drafts : {}), [question]: draft },
      })),
    dictation,
    answers: answersIn(questions, drafts),
    held: refusal === null ? draftsHeld(questions, drafts) : DICTATION_OPEN,
  };
}

/**
 * The questions, each a group of controls named by its question. Several are headed
 * by theirs, numbered as the previews beside them name it. One alone is headed by its
 * reading's title, so its name is said and not drawn again.
 *
 * A SECTION'S TITLE AND NOT A FIELD'S LABEL, which the kit sets in capitals: a
 * question is a sentence, and `maxRetries` in one would read as MAXRETRIES.
 */
export function AnswerQuestions({
  questions,
  draft,
  disabled = false,
}: {
  questions: readonly RunAskedQuestion[];
  draft: QuestionsDraft;
  /** The answers are on their way, or are not this reader's to give. */
  disabled?: boolean;
}) {
  // ONLY WHERE A SEND CAN GO: a question whose "Something else" still waits for its words
  // has no answer either, and saying the rest can be sent without it would be untrue.
  const leftOut = draft.held === undefined ? leftOutWords(questions, draft.answers) : undefined;
  return (
    <Stack gap={6} className="run-questions">
      {questions.map((q, i) => {
        const named = renderTokens(q.question, `asked-${q.id}`, "text", true);
        const hint = q.multiple ? "Choose any that apply." : undefined;
        const answers = (
          <Answers
            question={q}
            draft={draft.drafts[q.id] ?? UNTOUCHED}
            onChange={(next) => draft.change(q.id, next)}
            dictation={draft.dictation}
            disabled={disabled}
          />
        );
        return questions.length > 1 ? (
          <FormSection
            key={q.id}
            role="group"
            title={
              <>
                {i + 1}. {named}
              </>
            }
            hint={hint}
          >
            {answers}
          </FormSection>
        ) : (
          <FormField key={q.id} as="fieldset" label={named} hideLabel helper={hint}>
            {answers}
          </FormField>
        );
      })}
      {leftOut && (
        <Text as="p" variant="caption" role="status">
          {leftOut}
        </Text>
      )}
    </Stack>
  );
}

/** One question's options, and "Something else" with the field it opens. */
function Answers({
  question,
  draft,
  onChange,
  dictation,
  disabled,
}: {
  question: RunAskedQuestion;
  draft: AnswerDraft;
  onChange: (draft: AnswerDraft) => void;
  dictation: DictationSource;
  disabled: boolean;
}) {
  // AN OPTION IS A CONTROL, so its references are drawn with their marks and never
  // as links, which would steal the press.
  const words = (text: string, key: string) =>
    renderTokens(text, `${key}-${question.id}`, "text", true);
  const field = (
    <Composer
      label="Something else"
      value={draft.words}
      onChange={(said) => onChange({ ...draft, words: said })}
      maxLength={WORDS_MAX}
      placeholder="Answer in your own words"
      rows={2}
      disabled={disabled}
      dictation={dictation}
      autoFocus
    />
  );
  if (!question.multiple) {
    return (
      <ChoiceList
        label={question.question}
        disabled={disabled}
        value={draft.other ? OTHER : (draft.options[0] ?? null)}
        onChange={(value) =>
          onChange({
            ...draft,
            other: value === OTHER,
            options: value === OTHER ? [] : [value],
          })
        }
        options={[
          ...question.options.map((o) => ({
            value: o.id,
            label: words(o.label, `option-${o.id}`),
            detail: o.detail ? words(o.detail, `detail-${o.id}`) : undefined,
            tag: question.recommended?.includes(o.id) ? "Recommended" : undefined,
          })),
          { value: OTHER, label: "Something else", separated: true, panel: field },
        ]}
      />
    );
  }
  return (
    <Stack gap={1}>
      {question.options.map((o) => (
        <Checkbox
          key={o.id}
          label={
            <>
              {words(o.label, `option-${o.id}`)}
              {question.recommended?.includes(o.id) && " (Recommended)"}
            </>
          }
          description={o.detail ? words(o.detail, `detail-${o.id}`) : undefined}
          disabled={disabled}
          checked={draft.options.includes(o.id)}
          onCheckedChange={(ticked) =>
            onChange({
              ...draft,
              options: ticked
                ? [...draft.options, o.id]
                : draft.options.filter((chosen) => chosen !== o.id),
            })
          }
        />
      ))}
      <Checkbox
        label="Something else"
        disabled={disabled}
        checked={draft.other}
        onCheckedChange={(other) => onChange({ ...draft, other })}
      />
      {draft.other && field}
    </Stack>
  );
}

/**
 * The questions as they are read back, by the numbers they were asked under, each
 * with what was chosen of it or said. `answers` is null where the lot was answered
 * in words of their own, which stand elsewhere, so no question reads as left out.
 */
export function AnsweredQuestions({
  questions,
  answers,
}: {
  questions: readonly RunAskedQuestion[];
  answers: readonly RunQuestionAnswer[] | null;
}) {
  return (
    <List
      variant="numbered-divided"
      density="compact"
      aria-label="Questions"
      className="run-questions"
    >
      {questions.map((q) => {
        const answer = answers?.find((a) => a.question === q.id);
        const chosen = chosenOf(q, answer);
        return (
          <ListItem key={q.id}>
            <Stack gap={1}>
              <Text>{renderTokens(q.question, `asked-${q.id}`, "text", true)}</Text>
              {answers !== null && (
                <Text as="div" tone={answer ? "primary" : "tertiary"}>
                  {!answer && "Not answered"}
                  {chosen.map((o, i) => (
                    <span key={o.id}>
                      {i > 0 && ", "}
                      <strong>
                        {renderTokens(o.label, `chosen-${q.id}-${o.id}`, "text", true)}
                      </strong>
                      {o.recommended && " (Recommended)"}
                    </span>
                  ))}
                  {answer?.words && <Said quoted={renderQuoted(answer.words, CHECKED_WORDS)} />}
                </Text>
              )}
            </Stack>
          </ListItem>
        );
      })}
    </List>
  );
}
