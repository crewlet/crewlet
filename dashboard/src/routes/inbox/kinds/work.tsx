/** An update about a task. */

import { ReadingPaneLead, ReadingPaneQuote, ReadingPaneTitle, Text } from "@crewlethq/ui";
import { askStateWords } from "~/lib/askState.ts";
import { renderTokens } from "~/lib/markdown.ts";
import { moment, noticeFloor, noticeNote, noticeText, noticeTitle } from "../model.ts";
import { NoticeActions } from "../NoticeActions.tsx";
import { Conversation } from "./Conversation.tsx";
import type { KindProps, WorkRow } from "./pane.ts";

export function NoticePane({
  row,
  frame,
  index,
  now,
  zone,
  maxSnoozeAhead,
  onSettled,
}: KindProps<WorkRow>) {
  const { notice } = row;
  const said = noticeText(notice, index);
  const comment = notice.comment_id ?? "";
  const ask = notice.ask;
  // A COMMENT QUOTED WHOLE ABOVE is not listed again below it; one the notice
  // carries only a preview of (cut at the engine's excerpt bound, and marked
  // so) stays in the conversation, where it is read in full.
  const whole = !said.endsWith("…");
  return (
    <>
      {frame.byline(
        <>
          <strong>{frame.name}</strong>
          {frame.task && <> on {frame.task}</>}
        </>,
        noticeNote(notice, (at) => moment(at, now)),
      )}
      <ReadingPaneTitle>{noticeTitle(notice)}</ReadingPaneTitle>
      {said &&
        (comment ? (
          <ReadingPaneQuote>
            <p>{renderTokens(said, "said", "checked")}</p>
          </ReadingPaneQuote>
        ) : (
          <ReadingPaneLead>
            <p>{renderTokens(said, "said", "checked")}</p>
          </ReadingPaneLead>
        ))}
      {ask && (
        <Text as="p" variant="caption">
          {askStateWords(ask, (at) => moment(at, now))}
        </Text>
      )}
      <NoticeActions
        notice={notice}
        source="tracker"
        seen={noticeFloor([notice])}
        now={now}
        zone={zone}
        maxSnoozeAhead={maxSnoozeAhead}
        onSettled={() => onSettled(null)}
      />
      <Conversation
        item={frame.address}
        itemKey={frame.itemKey}
        of={comment ? { kind: "comment", comment, whole } : { kind: "item" }}
        label={
          comment
            ? whole
              ? "Replies to this comment"
              : "The comment and its replies"
            : "Conversation on this task"
        }
        to={frame.who ? frame.name : frame.itemKey || frame.name}
        replyTo={comment || undefined}
        placeholder={
          frame.who
            ? `Reply to ${frame.name}. @mention to bring someone in.`
            : `Comment on ${frame.itemKey || "the task"}. @mention to bring someone in.`
        }
        index={index}
        now={now}
      />
    </>
  );
}
