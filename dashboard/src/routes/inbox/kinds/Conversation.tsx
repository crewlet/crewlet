/** The conversation under a question or an update. */

import { ReadingPaneSection } from "@crewlethq/ui";
import { Composer } from "~/components/Composer.tsx";
import type { OrgIndex } from "~/lib/seats.ts";
import { Thread, type ThreadOf } from "../Thread.tsx";

/** The conversation under the answer, with the reply box at its end. */
export function Conversation({
  item,
  itemKey,
  of,
  label,
  to,
  replyTo,
  placeholder,
  index,
  now,
}: {
  /** The task's address ([itemAddress]), or "" for no conversation. */
  item: string;
  /** The key the reply's toast names the task by, or "". */
  itemKey: string;
  of: ThreadOf;
  /** What is below it, said exactly. */
  label: string;
  /** Who the reader is replying to, by name. */
  to: string;
  /** The comment a reply answers; undefined for a comment on the task; null for no box. */
  replyTo: string | null | undefined;
  placeholder: string;
  index: OrgIndex;
  now: number;
}) {
  if (!item) return null;
  return (
    <ReadingPaneSection label={label}>
      <Thread item={item} of={of} index={index} now={now} />
      {replyTo !== null && (
        <Composer
          item={item}
          label={itemKey}
          mode={replyTo ? { kind: "reply", replyTo } : { kind: "reply" }}
          to={to}
          index={index}
          placeholder={placeholder}
        />
      )}
    </ReadingPaneSection>
  );
}
