/**
 * What whatever runs the engine tells every member: a maintenance window, a
 * limit reached, a billing problem. Each open notice on the company's limits
 * record (`operator_notices`) is a banner across the top of every screen, the
 * most severe first (ADR-0198).
 *
 * NOBODY DISMISSES ONE: it ends when its end passes or the writer removes it,
 * so a member who closed it would miss the window it announces. Asked again
 * every few minutes and on coming back to the tab, since nothing pushes it.
 */

import { useEffect, useState } from "react";
import { Callout } from "@crewlethq/ui";
import type {
  OperatorNotice,
  OperatorNoticeKind,
  OperatorNoticeSeverity,
} from "~/contract/operatorNotices.ts";
import { fmtDateTime } from "~/lib/format.ts";
import { useQuery } from "~/lib/useQuery.ts";

/**
 * How often the notices are asked again. FIVE MINUTES: a notice is set ahead
 * of what it announces, so a tab learns of a maintenance window well before
 * it starts, at one small read per tab.
 */
export const NOTICES_POLL_MS = 5 * 60_000;

/** Each kind in a word, said before the notice's own words. */
const KIND_WORDS: Record<OperatorNoticeKind, string> = {
  maintenance: "Maintenance",
  limit: "Limit",
  billing: "Billing",
  general: "Notice",
};

/** A kind in a word; one a later engine adds is said as a notice. */
export function kindWords(kind: OperatorNoticeKind): string {
  return Object.hasOwn(KIND_WORDS, kind) ? KIND_WORDS[kind] : "Notice";
}

/** The kit's tone for a severity; one a later engine adds is drawn as a warning. */
export function noticeTone(severity: OperatorNoticeSeverity): "info" | "warning" | "danger" {
  if (severity === "info") return "info";
  if (severity === "critical") return "danger";
  return "warning";
}

/** Whether a notice is still open at now: no end, or an end ahead. */
export function openAt(notice: OperatorNotice, now: number): boolean {
  return notice.ends_at === undefined || Date.parse(notice.ends_at) > now;
}

export function OperatorNotices() {
  const { data } = useQuery("operator_notices", undefined, {
    pollMs: NOTICES_POLL_MS,
    refetchOnFocus: true,
  });
  const [now, setNow] = useState(() => Date.now());
  const notices = (data?.notices ?? []).filter((n) => openAt(n, now));
  // THE SOONEST END REDRAWS THE STRIP, so a window that closes between two
  // reads leaves the screen when it closes rather than at the next read.
  const soonest = Math.min(
    ...notices.flatMap((n) => (n.ends_at === undefined ? [] : [Date.parse(n.ends_at)])),
  );
  useEffect(() => {
    if (!Number.isFinite(soonest)) return;
    const timer = setTimeout(() => setNow(Date.now()), Math.max(0, soonest - Date.now()) + 1);
    return () => clearTimeout(timer);
  }, [soonest]);
  if (notices.length === 0) return null;
  return (
    <div aria-label="Notices from whoever runs this engine" role="region">
      {notices.map((n) => (
        <Callout key={n.id} variant={noticeTone(n.severity)} layout="banner" title={n.title}>
          <span className="t-caption">{kindWords(n.kind)}. </span>
          {n.body}
          {n.ends_at !== undefined && (
            <span className="t-caption"> Until {fmtDateTime(n.ends_at)}.</span>
          )}
        </Callout>
      ))}
    </div>
  );
}
