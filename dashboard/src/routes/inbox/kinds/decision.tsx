/** A question an agent's executor waits on, and its answer. */

import { useEffect, useRef, useState } from "react";
import {
  Button,
  Composer as Field,
  Inline,
  ReadingPaneLead,
  ReadingPaneOutcome,
  ReadingPaneReasoning,
  ReadingPaneTitle,
  RefusalStrip,
  Stack,
  Text,
} from "@crewlethq/ui";
import { pressable, RefusalNote, WriteButton } from "~/components/WriteButton.tsx";
import { holdLine } from "~/components/DecisionRow.tsx";
import type { RunAnswer } from "~/components/answers.tsx";
import { AnswerChoices, AnsweredChoices } from "~/components/AnswerChoices.tsx";
import {
  AnsweredQuestions,
  AnswerQuestions,
  useQuestionsDraft,
} from "~/components/AnswerQuestions.tsx";
import { useAct } from "~/lib/useAct.ts";
import { runAskTexts, unanswerable, useRunsBoard } from "~/lib/runs.ts";
import { useFocusLanding } from "~/lib/focusLanding.ts";
import { RunQuestion } from "~/components/RunQuestion.tsx";
import { answerFate, closedAt, type GivenAnswer } from "../answerFate.ts";
import { TokenScope } from "~/components/InlineToken.tsx";
import { CHECKED_WORDS, renderInline, renderMarkdown, renderTokens } from "~/lib/markdown.ts";
import type { ExecutorRow, RunQuestionAnswer } from "~/protocol/index.ts";
import { questionWithheld } from "~/lib/access.ts";
import { useDictation } from "~/lib/dictation/source.ts";
import { Evidence } from "./Evidence.tsx";
import { answeredWith } from "./Outcome.tsx";
import { ASKED, type KindProps, type RunRow } from "./pane.ts";
import { RunLink, StandingLine } from "./RunLines.tsx";

/**
 * An executor parked on a question, read as an ask is: its question as the
 * title (`RunQuestion`), its context as Markdown, the executor's
 * recommendation with the evidence it cites, then the answer. A question that
 * asked to choose is answered with one press of an option (`answer_executor{turn_id, launch_id,
 * choice}`), the recommended one first and filled, through the same buttons
 * an ask's options are (`AnswerChoices`); "Something else", and an open
 * question from the start, answers in words (`answer_executor{turn_id, launch_id,
 * answer}`). Several questions at once are one form (`AnswerQuestions`), sent
 * together (`answer_executor{turn_id, launch_id, answers}`). Every answer names the
 * question this pane drew by the launch that asked it.
 */
export function RunPane({ row, frame, index, now, answered, onSettled }: KindProps<RunRow>) {
  const { run } = row.subject;
  const write = useAct("answer_executor");
  const dictation = useDictation();
  const [text, setText] = useState("");
  // "SOMETHING ELSE" OPENED THE FIELD in the options' place.
  const [open, setOpen] = useState(false);
  // THE OPTION BEING SENT, which its button says while the write is out.
  const [chosen, setChosen] = useState<string | null>(null);
  // THE ANSWER THE ENGINE ACCEPTED, and what it said back about it: the
  // question it answers and the answer's own id. `pending` is all the press
  // can say; the executor's own record says the rest (see `answerFate`).
  const [given, setGiven] = useState<GivenAnswer | null>(null);
  // WHY THE LAST ANSWER WAS NOT USED, said until the person answers again.
  const [unused, setUnused] = useState<string | null>(null);
  // ANSWERED BY SOMEBODY ELSE FIRST: nothing is left to answer here.
  const [superseded, setSuperseded] = useState(false);
  // THE ENGINE REFUSED THIS ANSWER because the question was answered, and
  // whether it said so in its own sentence (`worded`), the refusal's
  // `detail`, which names who answered. An older node may send none, and
  // the dashboard's sentence for the code, which names nobody, is drawn.
  // When it was answered is said beside it off the executor's record, on the
  // reader's own clock.
  const [refusedAnswered, setRefusedAnswered] = useState<{ worded: boolean } | null>(null);
  const board = useRunsBoard();
  const record = board.data?.runs.find((r) => r.turn_id === run.turn_id);
  // WHETHER THIS ANSWER WAS SEEN ON THE EXECUTOR'S RECORD, so a record that
  // then goes away is read as the executor finishing with it rather than as
  // its ending.
  const seenTaken = useRef(false);
  // WHAT THE PANE SAYS WAS ANSWERED: the answer sent from it, or the one the
  // executor took before it opened, which has no fate left to follow.
  const said = given?.answer ?? answered ?? null;
  // READ ONCE THE BOARD HAS ANSWERED: its data is null until then, never
  // undefined, and a record not read yet says nothing about an ending.
  const fate = given
    ? answerFate(given, record, board.data !== null, seenTaken.current)
    : answered
      ? "taken"
      : null;
  if (fate === "recorded" || fate === "taken") seenTaken.current = true;
  const taken = said !== null && fate === "taken" ? answeredWith(said) : null;
  // THE OUTCOME TAKES THE FOCUS from the control that sent the answer, which
  // it replaces.
  const landing = useFocusLanding(given !== null);
  const question = (run.question ?? "").trim();
  const context = run.question_context.trim();
  const decision = run.decision;
  const options = decision?.options ?? [];
  const recommended = options.find((o) => o.id === decision?.recommended);
  const questions = run.questions ?? [];
  const several = useQuestionsDraft(questions);
  // A QUESTION THIS READER CAN'T SEE IS NOT ASKED OF THEM: the answer form
  // asked for an answer to a question it never showed.
  const hidden = questionWithheld(run);
  // THE EXECUTOR'S OWN TASK AND THE EXECUTOR ITSELF ARE NOT EVIDENCE of
  // anything: the byline names the one and the line at the end opens the other.
  const evidence = (decision?.evidence ?? []).filter(
    (ev) =>
      !(ev.kind === "task" && (ev.ref === run.work_item?.id || ev.ref === run.work_item?.key)) &&
      !(ev.kind === "run" && ev.ref === run.turn_id),
  );
  const chips = evidence.length > 0 ? <Evidence list={evidence} /> : null;
  // THE REASONING SITS WITH WHAT IT RECOMMENDS, and goes once an answer is
  // sent: what is left to read then is the answer.
  const reasoning =
    !said && recommended && decision?.rationale
      ? { label: recommended.label, text: decision.rationale }
      : null;
  const inWords = options.length === 0 || open;
  const hold = holdLine(run, now);
  const notYet = unanswerable(run);
  const blocked = notYet ?? (text.trim() ? undefined : "Write the answer first.");
  // ONCE PER ANSWER: telling the screen redraws it, and the screen's
  // callback is a new one on every draw, so the fate is said once.
  const told = useRef<string | null>(null);

  useEffect(() => {
    if (!given || fate === null || fate === "sent") return;
    if (told.current === given.answerId + fate) return;
    told.current = given.answerId + fate;
    if (fate === "recorded") {
      // RECORDED ON THE EXECUTOR, its resume waiting for the seat: answered, and
      // kept open, saying what the seat is doing first.
      onSettled("Answered", given.answer, true);
      return;
    }
    if (fate === "taken") {
      onSettled("Answered", given.answer);
      return;
    }
    if (fate === "ended") {
      // NEITHER ANSWERED NOR REFUSED: the executor is no longer running, and
      // that is all the record says. Kept open, as sent, with that said
      // beside it.
      return;
    }
    // NOT USED, so the person is told so and why, never left looking at
    // "Sent" for an answer the executor will not read.
    if (fate === "superseded" || fate === "refused") {
      // A REFUSAL CLOSED THE QUESTION, no answer: said as the reply that
      // reached it first, never as "another answer", which the executor
      // carries on with.
      setUnused(
        fate === "refused"
          ? `Your answer was not used: a reply in the conversation reached the question first and was too long for ${frame.name}’s executor to take, so it was not used either. If the executor still needs an answer, it asks again.`
          : "Your answer was not used: another answer was recorded first.",
      );
      setSuperseded(true);
    } else {
      setUnused(
        fate === "declined"
          ? `${frame.name}’s executor could not use your answer and is waiting on its question again. Answer it again.`
          : `${frame.name}’s executor moved on to a new question before your answer reached it. Answer the question above.`,
      );
    }
    setGiven(null);
    onSettled(null, undefined, true);
  }, [fate, given, frame.name, onSettled, record, now]);

  // THE SEAT'S OTHER WORK, while this answer waits for it: its executor on
  // another turn holding the seat.
  const busyOn = board.data?.runs.find(
    (r) =>
      r.agent_handle === run.agent_handle &&
      r.turn_id !== run.turn_id &&
      (r.status === "launching" || r.status === "running" || r.status === "resumed"),
  );

  // ONE SEND for a choice, for words and for several answers: the press differs
  // only in what it carries, and the answer's fate is read the same way after it.
  const send = async (
    args: { choice: string } | { answer: string } | { answers: RunQuestionAnswer[] },
    said: RunAnswer,
  ) => {
    // THE QUESTION THIS PANE DREW rides the answer, so an executor that moved
    // on to another one refuses it rather than taking it as that one's answer.
    const result = await write.run(
      { turn_id: run.turn_id, launch_id: run.asked_in, ...args },
      { done: `Sent your answer to ${frame.name}’s executor` },
    );
    // THE RECORD IS ASKED AGAIN by the refusal itself: already_answered and
    // conflict (the executor asks another question now) are codes that look
    // again at what the press would have moved (protocol/writeOutcome.ts),
    // executors and decisions among it. Who answered and when arrive
    // without a read of this pane's own, and so does the question the
    // executor asks now, which this pane then draws under the engine's sentence.
    setRefusedAnswered(
      result?.kind === "refused" && result.code === "already_answered"
        ? { worded: result.detail !== "" }
        : null,
    );
    if (result && (result.kind === "applied" || result.kind === "pending")) {
      const receipt = (result.receipt ?? {}) as { launch_id?: unknown; answer_id?: unknown };
      setUnused(null);
      seenTaken.current = false;
      setGiven({
        answer: said,
        launchId: typeof receipt.launch_id === "string" ? receipt.launch_id : (run.asked_in ?? ""),
        answerId: typeof receipt.answer_id === "string" ? receipt.answer_id : "",
      });
      // SENT, NOT ANSWERED: the row stays open, marked as sent, until the
      // executor's record says the answer was taken or why it was not.
      onSettled("Sent", said, true);
    }
  };
  const sendWords = () => {
    if (!pressable(write, blocked)) return;
    const answer = text.trim();
    void send({ answer }, { kind: "reply", text: answer });
  };
  const unsent = notYet ?? several.held;
  const sendAnswers = () => {
    if (!pressable(write, unsent)) return;
    const { answers } = several;
    void send({ answers }, { kind: "answers", questions, answers });
  };
  const choose = (choice: string) => {
    const option = options.find((o) => o.id === choice);
    if (!option) return;
    setChosen(choice);
    void send(
      { choice },
      {
        kind: "choice",
        id: option.id,
        label: option.label,
        recommended: option.id === decision?.recommended,
      },
    );
  };
  // WHO ANSWERED IS SAID ONCE. The engine's sentence for the refusal names
  // them while it is drawn, so the line beside it says only when; where the
  // strip is the dashboard's own sentence, or the reader dismissed it,
  // nothing else on the pane names them, and the line does.
  const answererNamed = refusedAnswered?.worded === true && write.refusal !== null;
  return (
    <TokenScope texts={runAskTexts(run)}>
      <>
        {frame.byline(
          <>
            <strong>{frame.name}</strong>
            {"’s executor"}
            {decision && ASKED[decision.role] ? ` ${ASKED[decision.role]}` : ""}
            {frame.task && <> on {frame.task}</>}
          </>,
        )}
        <StandingLine run={run} index={index} />
        {question ? (
          <RunQuestion question={question} />
        ) : (
          <ReadingPaneTitle>
            {hidden
              ? "This executor is waiting on a question you can’t see."
              : "The executor paused on a question"}
          </ReadingPaneTitle>
        )}
        {context && (
          <ReadingPaneLead>
            {renderMarkdown(context, { ...CHECKED_WORDS, scoped: true })}
          </ReadingPaneLead>
        )}
        {reasoning ? (
          <ReadingPaneReasoning
            title={
              <>
                {`${frame.name} recommends `}
                <strong>{renderTokens(reasoning.label, "recommended", "text", true)}</strong>
              </>
            }
            footer={chips}
          >
            <p>{renderInline(reasoning.text, "reasoning", { ...CHECKED_WORDS, scoped: true })}</p>
          </ReadingPaneReasoning>
        ) : (
          chips
        )}
        {said !== null && decision && (
          // THE OPTIONS STAY, THE ONE CHOSEN MARKED, as an answered
          // executor's pane reads them once it has left Needs you.
          <AnsweredChoices
            options={options}
            recommended={decision.recommended}
            chosen={said.kind === "choice" ? said.id : null}
          />
        )}
        {said !== null && questions.length > 1 && (
          <AnsweredQuestions
            questions={questions}
            answers={said.kind === "answers" ? said.answers : null}
          />
        )}
        {said !== null ? (
          // PENDING UNTIL THE EXECUTOR TOOK IT: sent, recorded or ended is
          // never the success check a used answer gets.
          <>
            <ReadingPaneOutcome {...landing} tone={taken ? "done" : "pending"}>
              {taken ? (
                taken.line
              ) : fate === "recorded" ? (
                <>
                  Answer recorded.{" "}
                  {busyOn
                    ? busyLine(busyOn, frame.name)
                    : `${frame.name}’s executor picks it up next.`}
                </>
              ) : fate === "ended" ? (
                <>Answer sent. {frame.name}’s executor is no longer running.</>
              ) : (
                <>Answer sent. Waiting for {frame.name}’s executor to take it.</>
              )}
            </ReadingPaneOutcome>
            {taken?.under}
          </>
        ) : superseded ? (
          // THE PANE'S OWN SENTENCE names nobody, so the line beside it says
          // whose answer was used as well as when.
          <Stack gap={2}>
            {unused && <RefusalStrip onDismiss={() => setUnused(null)}>{unused}</RefusalStrip>}
            {record?.answered_at && (
              <Text as="p" variant="caption">
                {closedAt(record, now, true)}
              </Text>
            )}
          </Stack>
        ) : hidden ? (
          <Text as="p" variant="body">
            Its lead or an admin can answer it.
          </Text>
        ) : (
          <Stack gap={2}>
            {unused && <RefusalStrip onDismiss={() => setUnused(null)}>{unused}</RefusalStrip>}
            {questions.length > 0 ? (
              <Stack gap={4}>
                <AnswerQuestions
                  questions={questions}
                  draft={several}
                  disabled={!write.access.can || write.busy}
                />
                <Inline>
                  <WriteButton
                    write={write}
                    variant="primary"
                    blocked={unsent}
                    showRefusal={false}
                    onPress={sendAnswers}
                  >
                    {questions.length > 1 ? "Send answers" : "Send answer"}
                  </WriteButton>
                </Inline>
                <RefusalNote write={write} />
              </Stack>
            ) : inWords ? (
              <>
                {/* THE FIELD TAKES THE FOCUS only when a press opened it:
                    stepping onto a question with j or k must not drop the
                    reader into a field. */}
                <Field
                  label="Your answer to the executor"
                  value={text}
                  onChange={setText}
                  onSubmit={sendWords}
                  placeholder="Answer as the harness will read it"
                  disabled={!write.access.can || write.busy}
                  autoFocus={open}
                  dictation={dictation}
                  actions={
                    <>
                      {options.length > 0 && (
                        <Button
                          size="small"
                          variant="ghost"
                          onClick={() => {
                            write.dismiss();
                            setOpen(false);
                          }}
                          disabled={write.busy}
                        >
                          Cancel
                        </Button>
                      )}
                      <WriteButton
                        write={write}
                        size="small"
                        variant="primary"
                        blocked={blocked}
                        showRefusal={false}
                        onPress={sendWords}
                      >
                        Send answer
                      </WriteButton>
                    </>
                  }
                />
                {/* THE REFUSAL'S SENTENCE, drawn here under the field and by
                    `AnswerChoices` under the options. */}
                <RefusalNote write={write} />
              </>
            ) : (
              <AnswerChoices
                write={write}
                options={options}
                recommended={decision?.recommended}
                pending={write.busy ? chosen : null}
                blocked={notYet}
                onChoose={choose}
                onSomethingElse={() => setOpen(true)}
              />
            )}
            {/* BESIDE THE REFUSAL'S SENTENCE, when the question was
                answered, on the reader's clock, off the executor's record, naming
                who answered only where nothing above it does ([answererNamed]). */}
            {refusedAnswered && record?.answered_at && (
              <Text as="p" variant="caption">
                {closedAt(record, now, !answererNamed)}
              </Text>
            )}
          </Stack>
        )}
        <RunLink turnId={run.turn_id} hold={hold} />
      </>
    </TokenScope>
  );
}

/**
 * What a seat whose executor is busy on another turn is doing, for an answer
 * waiting on it: "The Senior Backend Engineer is busy executing GP-4 and picks
 * this up next."
 */
function busyLine(busy: ExecutorRow, name: string): string {
  const who = busy.role ? `The ${busy.role}` : name;
  if (busy.ending) {
    // OVER, and still holding the seat: its ending records how its turn ended
    // before the seat takes its next work, this answer's resume included.
    const turn = busy.work_item?.key ? `its turn on ${busy.work_item.key}` : "another turn";
    return `${who} is finishing ${turn} and picks this up next.`;
  }
  const on = busy.work_item?.key ? `executing ${busy.work_item.key}` : "executing another turn";
  return `${who} is busy ${on} and picks this up next.`;
}
