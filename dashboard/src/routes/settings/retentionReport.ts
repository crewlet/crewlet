/**
 * The retention report, asked the one way every reader of it asks: Backups &
 * retention, a log's own page, Gitlet's settings, Home's Backups widget and the
 * tests that stand them up. A module apart from the panels that draw it
 * (`Retention.tsx`), so a reader that draws none of them, Home among them,
 * fetches none.
 */

import { useQuery, type QueryResult } from "~/lib/useQuery.ts";
import type { RetentionReport } from "~/protocol/index.ts";

/** Sixty seconds: this document is assembled from coordination and three
 *  loops, and none of them moves faster than a tick. */
const RETENTION_POLL_MS = 60_000;

/**
 * ONE ANSWER PER PAGE, held by the page and handed to each panel, so the
 * alarms leading the page and the panels under them can never describe two
 * different reports, and a poll asks once rather than once per panel.
 */
export function useRetentionReport(enabled: boolean): QueryResult<RetentionReport> {
  return useQuery("retention", undefined, { pollMs: RETENTION_POLL_MS, enabled });
}
