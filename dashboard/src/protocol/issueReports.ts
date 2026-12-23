/**
 * `GET /diagnostics/issue-reports`: the `issue_reports` question, Settings ›
 * Diagnostics. The engine's own shape is `queries.IssueReportsAnswer`, and its
 * lists are always lists.
 */

/** Why this build sends nothing whatever the setting says, or nothing for one that may. */
export type IssueReportInert = "development" | "modified" | "no_commit";

/**
 * What became of a defect: kept for the company because it sends no reports
 * (`unsent`), kept because nobody outside may read of it (`held`), or how far its
 * report got.
 */
export type IssueReportStatus = "unsent" | "sending" | "filed" | "duplicate" | "failed" | "held";

/** One defect the engine found in itself. */
export interface IssueReportRow {
  class: string;
  title: string;
  fingerprint: string;
  /** When it was first and last recorded, which one that goes on is again after a while. */
  first_at: string;
  last_at: string;
  status: IssueReportStatus;
  /** The issue the relay named, "" where it named none. */
  issue: string;
  /** The exact report, as it went out or as it was kept. */
  payload: unknown;
}

/** What a report of one class would send. */
export interface IssueReportPreview {
  class: string;
  title: string;
  summary: string;
  payload: unknown;
}

export interface IssueReportsAnswer {
  /** The setting, as the node that answered applied it. */
  enabled: boolean;
  inert: IssueReportInert | "";
  relay: string;
  reports: IssueReportRow[];
  previews: IssueReportPreview[];
}
