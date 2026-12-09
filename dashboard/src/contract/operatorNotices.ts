/**
 * What whatever runs the engine tells every member (`operator_notices`,
 * `queries.OperatorNotices`): the open notices on the company's limits
 * record, the most severe first. Not the advisor's notices, which only an
 * administrator reads.
 *
 * Held against what the engine sends by
 * `internal/api/queries.TestTheDashboardReadsTheOperatorNoticesAsSent`.
 */

/** What a notice is about (`coord.NoticeKind`). */
export type OperatorNoticeKind = "maintenance" | "limit" | "billing" | "general";

/** How strongly a notice is drawn, from the least (`coord.NoticeSeverity`). */
export type OperatorNoticeSeverity = "info" | "warning" | "critical";

/** One open notice (`coord.OperatorNotice`). */
export interface OperatorNotice {
  id: string;
  kind: OperatorNoticeKind;
  /** One a later engine adds is drawn as a warning (`noticeTone`). */
  severity: OperatorNoticeSeverity;
  /** One line, the writer's words. */
  title: string;
  body?: string;
  /** When it closes, absent for one open until removed. */
  ends_at?: string;
}

/** The `operator_notices` answer. */
export interface OperatorNoticesAnswer {
  notices: OperatorNotice[];
}
