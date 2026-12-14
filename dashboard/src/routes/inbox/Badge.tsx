/**
 * The badge an inbox row leads with, wherever a row is drawn: the Inbox's
 * column and its pane, and Home's inbox widgets. A module apart from the
 * column (`InboxColumn.tsx`), so a reader that draws a badge, Home among them,
 * fetches no column.
 */

import { NamedGlyph } from "@crewlethq/icons/glyphs/registry";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import type { InboxRow, Who } from "./model.ts";

/** The badge a row leads with: its seat, the engine's mark for a condition, or nobody. */
export function Badge({ row, who, size = 24 }: { row: InboxRow; who: Who | null; size?: number }) {
  if (who) {
    return (
      <SeatAvatar name={who.name} kind={who.kind} avatar={who.avatar} size={size} decorative />
    );
  }
  if (row.kind === "condition") {
    return (
      <span className="attention-icon inbox-badge" data-severity={row.item.severity}>
        <NamedGlyph name={row.item.icon} size="sm" />
      </span>
    );
  }
  // A CODE NOTICE is about a change, which Gitlet's own mark draws.
  if (row.kind === "change") {
    return (
      <span className="attention-icon inbox-badge" aria-hidden="true">
        <NamedGlyph name="code" size="sm" />
      </span>
    );
  }
  // A CHANGE THE ENGINE MADE ITSELF names nobody: every person and every
  // credential bound to no seat is named by the record ([rowWho]), so what is
  // left is the engine's own mark.
  return (
    <span className="attention-icon inbox-badge" aria-hidden="true">
      <NamedGlyph name="cpu" size="sm" />
    </span>
  );
}
