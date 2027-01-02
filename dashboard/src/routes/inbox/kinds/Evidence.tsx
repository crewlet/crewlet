/** What a question cites, drawn under it. */

import { ButtonLink, Inline, InlineRef, peekClickHandler, Text } from "@crewlethq/ui";
import {
  ActivityGlyph,
  FileTextGlyph,
  LayersGlyph,
  SquareKanbanGlyph,
  SquareTerminalGlyph,
} from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { artifactPath } from "~/app/routes.ts";
import { describeLink } from "~/lib/inlineTokens.ts";
import { useLinkHosts } from "~/lib/linkHosts.ts";
import { peekHref, usePeekControls } from "~/app/frame/peekAddress.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { addressMark, InertAddress } from "~/components/InlineToken.tsx";
import { detailItem, itemAddress, labelAfterKey } from "~/lib/work.ts";
import type { WorkDecisionEvidence, WorkItem } from "~/protocol/index.ts";

/** What a decision cites, each linked to where it lives. */
export function Evidence({ list }: { list: readonly WorkDecisionEvidence[] }) {
  return (
    <Inline gap={2} wrap className="inbox-evidence">
      {list.map((ev, i) => (
        <EvidenceLink key={`${ev.kind}:${ev.ref}:${i}`} evidence={ev} />
      ))}
    </Inline>
  );
}

function EvidenceLink({ evidence }: { evidence: WorkDecisionEvidence }) {
  const look = { variant: "secondary", size: "small" } as const;
  switch (evidence.kind) {
    case "task":
      return <TaskEvidence id={evidence.ref} label={evidence.label} />;
    case "page":
      return (
        <ButtonLink
          {...look}
          href={href(["doclet", "pages", evidence.ref])}
          leadingIcon={<FileTextGlyph size="sm" />}
        >
          {evidence.label || "Page"}
        </ButtonLink>
      );
    case "turn":
      return (
        <ButtonLink
          {...look}
          href={href(["live", "turns", evidence.ref])}
          leadingIcon={<ActivityGlyph size="sm" />}
        >
          {evidence.label || "Turn trace"}
        </ButtonLink>
      );
    case "run":
      return (
        <ButtonLink
          {...look}
          href={href(["live", "executors", evidence.ref])}
          leadingIcon={<SquareTerminalGlyph size="sm" />}
        >
          {evidence.label || "Executor"}
        </ButtonLink>
      );
    case "artifact":
      return (
        <ButtonLink
          {...look}
          href={href(artifactPath(evidence.ref))}
          leadingIcon={<LayersGlyph size="sm" />}
        >
          {evidence.label || "Artifact"}
        </ButtonLink>
      );
    case "url":
      return <UrlEvidence raw={evidence.ref} />;
  }
  return null;
}

/**
 * An address the asker cited, by the Inbox's `checked` rule
 * (`LinkMode` in `lib/inlineTokens.ts`): a button only when the dashboard
 * builds it, on a host the company configured and rebuilt from what it names
 * ([LinkDescription.canonical]), labelled by the dashboard (the reference it
 * is, or its host and path) and marked with its app's mark.
 *
 * NEVER THE ASKER'S LABEL AND NEVER ITS ADDRESS AS WRITTEN: both are an
 * agent's words, and a button reading "Sign in to GitHub" that opens
 * `https://evil.example.net/?q=<what it read>` is the one press an injected
 * instruction needs. Any other address is drawn inert, as written, with its
 * mark, so the reader sees and can copy where it would go.
 */
function UrlEvidence({ raw }: { raw: string }) {
  const hosts = useLinkHosts();
  const said = describeLink(raw, hosts);
  if (said === null) return <Text variant="caption">{raw}</Text>;
  if (said.canonical) {
    // WHAT ITS MARK MEANS IS SAID before its words, and an identifier is set
    // in mono, as the same address reads in a sentence.
    return (
      <ButtonLink
        variant="secondary"
        size="small"
        href={said.canonical}
        external
        leadingIcon={addressMark(said, "sm")}
      >
        <InlineRef kind={said.app?.name} code={said.code}>
          {said.label}
        </InlineRef>
      </ButtonLink>
    );
  }
  return (
    <Text variant="caption">
      <InertAddress said={said} raw={raw} written={raw} />
    </Text>
  );
}

/**
 * A cited task, by its key and title as they are now, opened beside the Inbox
 * at its ADDRESS ([itemAddress]) once the read says which task it is.
 */
function TaskEvidence({ id, label }: { id: string; label?: string }) {
  const read = useQuery("work_item", { id });
  const task = read.data?.task;
  const peek = usePeekControls();
  const ref = { kind: "item" as const, id: read.data ? itemAddress(detailItem(read.data)) : id };
  return (
    <ButtonLink
      variant="secondary"
      size="small"
      href={peekHref(ref)}
      leadingIcon={<SquareKanbanGlyph size="sm" />}
      onClick={peekClickHandler(() => peek.open(ref))}
    >
      {task ? `${task.key} ${citedLabel(task, label)}` : label || "Task"}
    </ButtonLink>
  );
}

/**
 * What a cited task's button says after its key: the asker's label without a
 * copy of the key it already follows ([labelAfterKey]), or the task's title.
 */
function citedLabel(task: WorkItem, label: string | undefined): string {
  return labelAfterKey(label ?? "", [task.key, ...(task.former_keys ?? [])]) || task.title;
}
