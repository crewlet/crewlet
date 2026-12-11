/**
 * What whatever runs the engine tells every member (`operator_notices`,
 * `queries.OperatorNotices`): the open notices on the company's limits
 * record, the most severe first, and the features it withholds (ADR-0209).
 * Not the advisor's notices, which only an administrator reads.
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

/** A feature whatever runs the engine may withhold (`coord.Feature`). */
export type FeatureKey = "approvals" | "team_budgets" | "audit_log" | "audit_export";

/** One feature the company is withheld (`queries.WithheldFeature`). */
export interface WithheldFeature {
  feature: FeatureKey;
  /** The plan page to ask for it on, `want` set to it; absent where none is set. */
  plan_page?: string;
}

/** The `operator_notices` answer. */
export interface OperatorNoticesAnswer {
  notices: OperatorNotice[];
  withheld: WithheldFeature[];
}
