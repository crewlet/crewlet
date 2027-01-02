/** A question that was answered, read back. */

import {
  Link,
  ReadingPaneLead,
  ReadingPaneOutcome,
  ReadingPaneSection,
  ReadingPaneTitle,
  Stepper,
  type StepperStep,
  Text,
} from "@crewlethq/ui";
import { AnsweredChoices } from "~/components/AnswerChoices.tsx";
import { AnsweredQuestions } from "~/components/AnswerQuestions.tsx";
import { RunQuestion } from "~/components/RunQuestion.tsx";
import { TokenScope } from "~/components/InlineToken.tsx";
import { CHECKED_WORDS, renderInline, renderMarkdown } from "~/lib/markdown.ts";
import { nameOfIn, type OrgIndex } from "~/lib/seats.ts";
import { useViewer } from "~/lib/viewer.ts";
import { useAgents } from "~/lib/store-hooks.ts";
import { describeFollowUp } from "~/lib/work.ts";
import type { AnsweredWorkAsk } from "~/protocol/index.ts";
import {
  answeredQuestion,
  answeredTexts,
  type AnswerWords,
  answerWords,
  askHeadline,
  askIsMessage,
  closedReplyPlaceholder,
  type FollowThrough,
  followThrough,
  moment,
} from "../model.ts";
import { TaskLink } from "../TaskLink.tsx";
import { Conversation } from "./Conversation.tsx";
import { questionsOutcome, saidOutcome } from "./Outcome.tsx";
import type { AnsweredRow, Frame, KindProps } from "./pane.ts";
import { RunLink } from "./RunLines.tsx";

/** What each role was asked for, as an answered ask's byline says it. */
const WAS_ASKED: Readonly<Record<string, string>> = {
  approver: "asked for your approval",
  contributor: "asked for your input",
};

/**
 * An answered question, read in full: the page it was answered on with the
 * buttons replaced by the answer, an ask's or an executor's alike.
 *
 * WHO ANSWERED IS SAID, because it is not always the reader: a colleague may
 * answer a question put to you, and the line under the answer says so and
 * where to disagree.
 *
 * AN ASK'S goes on to what the asker has done with it since, then the
 * conversation, whose first entry is the answer with the option it chose.
 * WHAT HAPPENED NEXT IS FOUR STEPS (asked, answered, picked up, acted on),
 * the last two read from the asker's seat as it is now and from its first
 * record on the task since (`followed_up`). A person who asked has no seat
 * state to read, so their steps stop at the answer.
 *
 * AN EXECUTOR'S has no thread and no record on a task to follow, so the
 * reading is its ask itself: its context, and the options it offered with the
 * chosen one marked, or its several questions each with its answer, as `RunPane`
 * draws them once it is answered there, then the way to the executor.
 */
export function AnsweredPane({ row, frame, index, now }: KindProps<AnsweredRow>) {
  const { answered } = row;
  const viewer = useViewer();
  const words = answerWords(answered, viewer.owner, index);
  const run = "run" in answered ? answered.run : null;
  const ask = "run" in answered ? null : answered;
  const decision = run ? run.decision : ask?.ask.decision;
  const asked = (decision && WAS_ASKED[decision.role]) || "asked you";
  const questions = run?.questions ?? [];
  const answers = "run" in answered ? answered.answers : undefined;
  const outcome =
    questions.length > 0 && answers ? questionsOutcome(questions, answers) : saidOutcome(words);
  // An answered message is read whole, since its heading does not quote it.
  const context = run
    ? run.question_context.trim()
    : ask && askIsMessage(ask.ask)
      ? ask.ask.body.trim()
      : "";
  return (
    <TokenScope texts={answeredTexts(answered)}>
      <>
        {frame.byline(
          <>
            <strong>{frame.name}</strong>
            {run ? `’s executor ${asked}` : ` ${asked}`}
            {frame.task && <> on {frame.task}</>}
          </>,
        )}
        {run ? (
          <RunQuestion question={answeredQuestion(answered)} />
        ) : (
          <ReadingPaneTitle>
            {renderInline(ask ? askHeadline(ask.ask) : "", "question", {
              links: "text",
              scoped: true,
            })}
          </ReadingPaneTitle>
        )}
        {context && (
          <ReadingPaneLead>
            {renderMarkdown(context, { ...CHECKED_WORDS, scoped: true })}
          </ReadingPaneLead>
        )}
        {run && decision && (
          <AnsweredChoices
            options={decision.options}
            recommended={decision.recommended}
            chosen={words.kind === "choice" ? (answered.answer.choice ?? null) : null}
          />
        )}
        {questions.length > 1 && (
          <AnsweredQuestions questions={questions} answers={answers ?? null} />
        )}
        <ReadingPaneOutcome>
          {`${words.who} ${words.verb}`}
          {outcome.line}
        </ReadingPaneOutcome>
        {outcome.under}
        {words.replaced && <ReplacedBy replaced={words.replaced} />}
        {words.who !== "You" && words.kind !== "withdrawn" && (
          <Text as="p" variant="caption">
            {`${words.who} answered for you at ${moment(answered.answer.at, now)}. Reply below if you see it differently.`}
          </Text>
        )}
        {run && <RunLink turnId={run.turn_id} />}
        {ask && (
          <AskFollowThrough answered={ask} frame={frame} words={words} index={index} now={now} />
        )}
      </>
    </TokenScope>
  );
}

/** What now covers a withdrawn question: another work item, or a link. */
function ReplacedBy({ replaced }: { replaced: NonNullable<AnswerWords["replaced"]> }) {
  const item = replaced.item;
  return (
    <Text as="p" variant="caption">
      {"Now covered by "}
      {item ? (
        <TaskLink item={item} label={item.key} title={item.title} glyph />
      ) : replaced.url ? (
        <Link href={replaced.url} variant="quiet" size="inherit" external>
          {replaced.url}
        </Link>
      ) : null}
    </Text>
  );
}

/** What the asker of an answered ask has done with it since, and the conversation. */
function AskFollowThrough({
  answered,
  frame,
  words,
  index,
  now,
}: {
  answered: AnsweredWorkAsk;
  frame: Frame;
  words: AnswerWords;
  index: OrgIndex;
  now: number;
}) {
  const agents = useAgents();
  const ask = answered.ask;
  const seat = agents.find((a) => a.handle === ask.asked_by);
  const follow = followThrough(answered, frame.who?.kind === "agent" ? seat : undefined);
  return (
    <>
      {follow ? (
        <ReadingPaneSection label="What happened next">
          <Stepper
            label={`What ${frame.name} did with the answer`}
            orientation="vertical"
            steps={followSteps(answered, follow, frame.name, words, now, index)}
            current={
              follow.state === "acted" ? null : follow.state === "acting" ? "done" : "picked"
            }
            tone={follow.state === "held" ? "warning" : "info"}
            pulse={follow.state === "acting"}
          />
        </ReadingPaneSection>
      ) : null}
      <Conversation
        item={frame.address}
        itemKey={frame.itemKey}
        of={{ kind: "ask", comment: ask.comment }}
        label="Replies to this question"
        to={frame.name}
        replyTo={ask.comment}
        placeholder={closedReplyPlaceholder(words, frame.name)}
        index={index}
        now={now}
      />
    </>
  );
}

/** The four steps from the question to the work, as the pane draws them. */
function followSteps(
  answered: AnsweredWorkAsk,
  follow: FollowThrough,
  asker: string,
  words: AnswerWords,
  now: number,
  index: OrgIndex,
): StepperStep[] {
  const done = answered.followed_up;
  const picked: StepperStep = {
    id: "picked",
    label:
      follow.state === "waiting" || follow.state === "held"
        ? `${asker} picks it up`
        : `${asker} picked it up`,
  };
  if (follow.state === "held") {
    picked.status = "attention";
    picked.description =
      follow.reason === "paused"
        ? "Paused. It continues once resumed."
        : "Stopped. It continues once it can run.";
  } else if (follow.state === "waiting") {
    picked.description = "Not yet";
  } else if (follow.at) {
    picked.description = moment(follow.at, now);
  }
  return [
    { id: "asked", label: `${asker} asked`, description: moment(answered.ask.asked_at, now) },
    {
      id: "answered",
      label: words.kind === "withdrawn" ? `${words.who} withdrew it` : `${words.who} answered`,
      description: moment(answered.answer.at, now),
    },
    picked,
    {
      id: "done",
      label: follow.state === "acted" ? `${asker} acted on it` : `${asker} acts on it`,
      description: done
        ? describeFollowUp(done, { seatName: nameOfIn(index) })
        : follow.state === "acting"
          ? "Working on it now"
          : undefined,
    },
  ];
}
