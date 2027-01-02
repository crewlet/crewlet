/** A comment on an artifact. */

import {
  ButtonLink,
  ReadingPaneQuote,
  ReadingPaneSection,
  ReadingPaneTitle,
  Stack,
  Tag,
  Text,
} from "@crewlethq/ui";
import { artifactCard, artifactHeadline, artifactWords, noticeFloor } from "../model.ts";
import { NoticeActions } from "../NoticeActions.tsx";
import { artifactHref, ArtifactLink } from "~/components/ArtifactLink.tsx";
import type { ArtifactRow, KindProps } from "./pane.ts";

/** A comment on an artifact as a card shaped like a Worklet notice's ([artifactCard]), its thread
 *  one press away; every word is the notice's, so the list asks nothing per card. */
export function ArtifactNoticePane({
  row,
  frame,
  index,
  now,
  zone,
  maxSnoozeAhead,
  onSettled,
}: KindProps<ArtifactRow>) {
  const { notice } = row;
  const words = artifactWords(notice);
  const card = artifactCard(notice, index);
  const thread = card.thread;
  return (
    <>
      {frame.byline(
        <>
          <strong>{frame.name}</strong> on{" "}
          <ArtifactLink
            id={notice.artifact}
            known={artifactHeadline(notice)}
            to={artifactHref(notice.artifact)}
            words={notice.title || "an artifact"}
            fallback={<strong>{notice.title || "an artifact"}</strong>}
            quiet
          />
        </>,
        card.why,
      )}
      <ReadingPaneTitle>{words.heading}</ReadingPaneTitle>
      {words.excerpt && (
        <ReadingPaneQuote>
          <p>{words.excerpt}</p>
        </ReadingPaneQuote>
      )}
      {thread?.quote && (
        <ReadingPaneSection label="On the text">
          <ReadingPaneQuote>
            <p>{thread.quote}</p>
          </ReadingPaneQuote>
        </ReadingPaneSection>
      )}
      {thread && (
        <ReadingPaneSection label="Where the thread stands">
          <Stack gap={2}>
            <span>
              {thread.resolved ? (
                <Tag variant="success">{thread.status}</Tag>
              ) : (
                <Tag appearance="outline">{thread.status}</Tag>
              )}
            </span>
            <Text variant="caption">{thread.facts}</Text>
          </Stack>
        </ReadingPaneSection>
      )}
      <span>
        <ButtonLink variant="secondary" size="small" href={card.href}>
          Open the thread
        </ButtonLink>
      </span>
      <NoticeActions
        notice={notice}
        source="artifacts"
        seen={noticeFloor([notice])}
        now={now}
        zone={zone}
        maxSnoozeAhead={maxSnoozeAhead}
        onSettled={() => onSettled(null)}
      />
    </>
  );
}
