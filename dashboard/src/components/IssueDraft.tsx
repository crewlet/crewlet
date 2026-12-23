/**
 * An issue drafted for Crewlet's tracker (`lib/issueDraft.ts`), about a step a
 * review marked ([StepIssueDraft]), a bug the engine found in itself, or a finding the
 * Advisor's model put down to one: its title and its text, to edit, open in GitHub's
 * form or copy.
 *
 * IT FOLLOWS THE PAGE UNTIL A PERSON CHANGES IT. A finding is checked again
 * every hour and its counts move, which belongs in a draft nobody has touched
 * and never in one somebody is writing. What they wrote is kept for the tab
 * ([keptIssue]), and Discard changes lets the draft follow the page again.
 *
 * WHAT TO TAKE OUT IS SAID ABOVE THE PRESS: opening GitHub's form hands it the
 * text at once, before anything is filed there.
 */

import { useEffect, useState, type ReactNode } from "react";
import {
  Button,
  ButtonLink,
  Callout,
  CopyButton,
  FormField,
  Inline,
  Input,
  Text,
  Textarea,
} from "@crewlethq/ui";
import {
  boxesDraft,
  DraftBoxes,
  DraftBoxesContext,
  useDraftBox,
  useOpenBoxes,
} from "~/app/assistant/boxes.ts";
import { useAssistantDraft, useDraftState, writeVia } from "~/app/assistant/draft.ts";
import {
  issueDraft,
  issueLink,
  keepIssue,
  keptIssue,
  PRIVATE_REPORT,
  type IssueText,
  type StepsCounted,
} from "~/lib/issueDraft.ts";
import type { StepMark } from "~/lib/phases.ts";
import { useLastHealth } from "~/lib/useLastHealth.ts";

/**
 * A page that offers drafts of issues, every one within it told to Ask Crewlet
 * as ONE draft (`app/assistant/boxes.ts`): a page carries one, and two that each
 * declared their own would hide one another at every keystroke.
 */
export function IssueDrafts({ children }: { children: ReactNode }) {
  const [boxes] = useState(() => new DraftBoxes());
  return (
    <DraftBoxesContext.Provider value={boxes}>
      {children}
      <DeclaredDrafts boxes={boxes} />
    </DraftBoxesContext.Provider>
  );
}

/** A child of its own, so a keystroke renders the draft and this, never the page. */
function DeclaredDrafts({ boxes }: { boxes: DraftBoxes }) {
  const open = useOpenBoxes(boxes);
  useAssistantDraft(
    boxesDraft(open, {
      scope: "The issue you are drafting for Crewlet (not filed)",
      help:
        "An issue for Crewlet's public tracker, about a likely bug in Crewlet: each open " +
        "draft's title and description are fields. You can propose text for either. Anybody " +
        "can read an issue, so propose none that names a person, a company, a path or an " +
        "address. Where a description is cut, ask for the rest of it before you propose " +
        "another. Opening it on GitHub and filing it there stay the person's.",
    }),
  );
  return null;
}

/** What every draft says of itself. */
interface Drafted {
  /** What it is about, under which this tab keeps what somebody writes in it. */
  about: string;
  /** Where it stands among the page's drafts, which no other on the page shares. */
  place?: number;
}

/** The draft about a step a review marked, on a page within [IssueDrafts]. */
export function StepIssueDraft({
  mark,
  counted,
  ...drafted
}: Drafted & {
  mark: StepMark;
  /** How often its finding's turns met it, where a finding offers the draft. */
  counted?: StepsCounted | undefined;
}) {
  const version = useLastHealth()?.version ?? "";
  return (
    <IssueDraft {...drafted} topic={mark.tool} draft={issueDraft(mark, { version, counted })} />
  );
}

/** One draft, on a page within [IssueDrafts]. */
export function IssueDraft({
  about,
  place = 0,
  topic,
  draft,
}: Drafted & {
  /** What Ask Crewlet calls it by: "Title of the issue about {topic}". */
  topic: string;
  /** What the page would say now, until a person changes it. */
  draft: IssueText;
}) {
  const [written, setWritten] = useDraftState<IssueText | null>(() => keptIssue(about));
  useEffect(() => keepIssue(about, written), [about, written]);
  const text = written ?? draft;
  const link = issueLink(text);
  const change = (part: Partial<IssueText>) => setWritten((now) => ({ ...(now ?? text), ...part }));
  useDraftBox({
    path: `issue_${place}.title`,
    label: `Title of the issue about ${topic}`,
    hint: "One line",
    rank: place * 2,
    value: text.title,
    set: writeVia<string, IssueText | null>(setWritten, (title, now) => ({
      ...(now ?? text),
      title,
    })),
    refuses: (title) =>
      title.trim() === ""
        ? "An issue needs a title."
        : /[\r\n]/.test(title)
          ? "An issue's title is one line."
          : null,
  });
  useDraftBox({
    path: `issue_${place}.description`,
    label: `Description of the issue about ${topic}`,
    hint: "Markdown",
    rank: place * 2 + 1,
    value: text.body,
    set: writeVia<string, IssueText | null>(setWritten, (body, now) => ({
      ...(now ?? text),
      body,
    })),
    refuses: () => null,
  });
  return (
    <div className="col gap-3">
      <FormField label="Title">
        {(field) => (
          <Input
            id={field.id}
            aria-describedby={field.describedBy}
            width="full"
            value={text.title}
            onChange={(e) => change({ title: e.target.value })}
          />
        )}
      </FormField>
      <FormField label="Description">
        {(field) => (
          <Textarea
            id={field.id}
            aria-describedby={field.describedBy}
            autoResize
            value={text.body}
            onChange={(e) => change({ body: e.target.value })}
          />
        )}
      </FormField>
      <Callout
        variant="warning"
        title="An issue is public"
        action={
          <ButtonLink size="small" variant="secondary" href={PRIVATE_REPORT} external>
            Send a private report
          </ButtonLink>
        }
      >
        GitHub gets this text as soon as you open it there. Take out any name, path, address or
        message you wouldn't publish. A security problem never goes in a public issue.
      </Callout>
      {link.whole ? null : (
        <Text as="p" variant="caption" tone="secondary">
          The description is too long for a link. Copy it, then paste it into GitHub's form, which
          opens with the title alone.
        </Text>
      )}
      <Inline gap={2} wrap>
        <ButtonLink size="small" variant="primary" href={link.href} external>
          Open on GitHub
        </ButtonLink>
        <CopyButton
          text={text.body}
          label="Copy the description"
          copiedMessage="The description is on your clipboard"
          failedMessage="Your browser didn't allow copying. Select the description above and copy it"
          size="small"
          variant="secondary"
        />
        {written ? (
          <Button size="small" variant="ghost" onClick={() => setWritten(null)}>
            Discard changes
          </Button>
        ) : null}
      </Inline>
    </div>
  );
}
