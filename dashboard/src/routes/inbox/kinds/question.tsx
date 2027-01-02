/** A question put to the reader on a task, and its answer. */

import { useState } from "react";
import {
  ReadingPaneLead,
  ReadingPaneOutcome,
  ReadingPaneReasoning,
  ReadingPaneTitle,
  Text,
} from "@crewlethq/ui";
import { RefusalNote } from "~/components/WriteButton.tsx";
import { AnswerAsk, type RunAnswer } from "~/components/answers.tsx";
import { exactFence } from "~/components/ExactText.tsx";
import { useAct } from "~/lib/useAct.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useFocusLanding } from "~/lib/focusLanding.ts";
import { TokenScope } from "~/components/InlineToken.tsx";
import { CHECKED_WORDS, renderInline, renderMarkdown, renderTokens } from "~/lib/markdown.ts";
import { askContext, askHeadline, askIsItsTask, askTexts, noticeFloor } from "../model.ts";
import { Conversation } from "./Conversation.tsx";
import { Evidence } from "./Evidence.tsx";
import { answeredWith } from "./Outcome.tsx";
import { ASKED, type KindProps, type QuestionRow } from "./pane.ts";

export function AskPane({ row, frame, index, now, answered, onSettled }: KindProps<QuestionRow>) {
  const { ask } = row.subject;
  const { notices } = row;
  const decision = ask.decision;
  const options = decision?.options ?? [];
  const [open, setOpen] = useState(false);
  // THE ANSWER THE PANE OPENED ON, given before: the pane is drawn afresh
  // for each row, so this is the row's as it was opened.
  const [before] = useState<RunAnswer | null>(answered ?? null);
  const [answer, setAnswer] = useState<RunAnswer | null>(before);
  const mark = useAct("mark_inbox");
  // THE OUTCOME TAKES THE FOCUS from the option that sent it, which it
  // replaces: an answer given here, never the one the pane opened on.
  const landing = useFocusLanding(answer !== null && answer !== before);
  const recommended = options.find((o) => o.id === decision?.recommended);
  // AN ASK FILED WITH ITS TASK IS THE TASK'S TITLE, and what the asker wrote
  // beside it is the task's description (`create_work_item{ask}`), which the
  // ask row does not carry: read here, it is the context the person answers
  // from, as the task page shows it.
  const own = askIsItsTask(ask) && askContext(ask) === "";
  const task = useQuery(
    "work_item",
    { id: frame.address },
    { enabled: own && frame.address !== "" },
  );
  const context = own ? (task.data?.task.body ?? "").trim() : askContext(ask);
  // THE ASK'S OWN TASK IS NOT EVIDENCE of anything: the byline names it.
  const evidence = (decision?.evidence ?? []).filter(
    (ev) => !(ev.kind === "task" && (ev.ref === ask.id || ev.ref === ask.key)),
  );
  const chips = evidence.length > 0 ? <Evidence list={evidence} /> : null;
  // THE REASONING SITS WITH WHAT IT RECOMMENDS, and goes once the ask is
  // answered: what is left to read then is the answer.
  const reasoning =
    !answer && recommended && decision?.rationale
      ? { label: recommended.label, text: decision.rationale }
      : null;
  // A QUESTION ANSWERED IN WORDS is answered in its own field above, so the
  // conversation carries no second box.
  const inWords = options.length === 0 || open;
  const outcome = answer ? answeredWith(answer) : null;

  const onAnswered = (given: RunAnswer) => {
    setAnswer(given);
    const unread = notices.filter((n) => !n.read);
    if (unread.length > 0) {
      // HELD TO THE FURTHEST OF THE NOTICES IT NAMES, which the deciding node
      // waits for rather than refusing one this page was shown as unknown.
      void mark.run(
        { read: unread.map((n) => n.record_id), seen: noticeFloor(unread) },
        { done: "Marked read", quiet: true },
      );
    }
    onSettled("Answered", given);
  };

  return (
    <TokenScope texts={askTexts(ask)}>
      <>
        {frame.byline(
          <>
            <strong>{frame.name}</strong>
            {` ${(decision && ASKED[decision.role]) || "asks you"}`}
            {frame.task && <> on {frame.task}</>}
          </>,
        )}
        <ReadingPaneTitle>
          {renderInline(askHeadline(ask), "question", { links: "text", scoped: true })}
        </ReadingPaneTitle>
        {context && (
          <ReadingPaneLead>
            {renderMarkdown(context, {
              ...CHECKED_WORDS,
              scoped: true,
              // WHAT THE ANSWER APPROVES is drawn exactly, as its review draws it (`AskReview.tsx`).
              ...(ask.act && { fence: exactFence }),
            })}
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
        {outcome ? (
          <>
            <ReadingPaneOutcome {...landing}>{outcome.line}</ReadingPaneOutcome>
            {outcome.under}
          </>
        ) : (
          <AnswerAsk
            layout="buttons"
            item={frame.address}
            label={frame.itemKey}
            comment={ask.comment}
            asker={frame.name}
            askedBy={ask.asked_by}
            question={ask.decision?.question}
            act={ask.act}
            body={ask.body}
            shown={context !== "" && context === ask.body.trim()}
            options={options}
            recommended={decision?.recommended}
            open={open}
            onOpenChange={setOpen}
            onAnswered={onAnswered}
          />
        )}
        {decision?.inform && !answer && (
          <Text as="p" variant="caption">
            {`Your answer is also posted to #${decision.inform.channel}.`}
          </Text>
        )}
        <RefusalNote write={mark} />
        <Conversation
          item={frame.address}
          itemKey={frame.itemKey}
          of={{ kind: "ask", comment: ask.comment }}
          label="Replies to this question"
          to={frame.name}
          replyTo={inWords && !answer ? null : ask.comment}
          placeholder="Reply without answering. @mention to bring someone in."
          index={index}
          now={now}
        />
      </>
    </TokenScope>
  );
}
