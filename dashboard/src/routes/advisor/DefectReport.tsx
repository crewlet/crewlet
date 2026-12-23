/**
 * What a finding of a bug in Crewlet's own code rests on, and what to do with it:
 * the engine's record of the bug (`issue_reports`), under the fingerprint the
 * finding's fix names. An issue drafted from it, or the report to hand over
 * privately where a public one would show how to crash an engine.
 *
 * ONE THE ENGINE HAS SENT ITSELF NEEDS NO DRAFT, as after somebody turned its
 * reports on, and the page says where it is. A draft somebody wrote in stays.
 */

import { Link, Text } from "@crewlethq/ui";
import { QueryState } from "~/components/common.tsx";
import { IssueDraft } from "~/components/IssueDraft.tsx";
import { KeptReport } from "~/components/KeptReport.tsx";
import { defectDraft, issuesAbout, keptIssue } from "~/lib/issueDraft.ts";
import type { AdvisorFindingDetail } from "~/protocol/advisorFindings.ts";
import type { IssueReportRow, IssueReportsAnswer } from "~/protocol/issueReports.ts";
import { useIssueReports } from "./api.ts";

export function DefectReport({
  finding: f,
  about,
}: {
  finding: AdvisorFindingDetail;
  about: string;
}) {
  const read = useIssueReports();
  const row = read.data?.reports.find((r) => r.fingerprint === f.fix.target);
  return (
    <section className="col gap-2" aria-labelledby="advisor-defect">
      <Text as="h3" variant="label" id="advisor-defect">
        {row?.status === "held" ? "The report" : "The draft issue"}
      </Text>
      <QueryState
        error={read.error}
        refusal={read.refusal}
        detail={read.detail}
        loading={read.loading && !read.data}
      >
        {read.data && !row ? (
          <Text as="p" variant="caption" tone="secondary">
            The engine no longer has its record of this bug, so there is nothing to draft an issue
            from.
          </Text>
        ) : null}
        {row?.status === "held" ? <KeptReport payload={row.payload} /> : null}
        {read.data && row && row.status !== "held" ? (
          <Drafted row={row} inert={read.data.inert} about={about} />
        ) : null}
      </QueryState>
    </section>
  );
}

/** The issue drafted from `row`, or where the engine's own report of it stands. */
function Drafted({
  row,
  inert,
  about,
}: {
  row: IssueReportRow;
  inert: IssueReportsAnswer["inert"];
  about: string;
}) {
  const sent = row.issue !== "" || ["sending", "filed", "duplicate"].includes(row.status);
  return (
    <>
      {sent ? (
        <Text as="p">
          Crewlet has sent its own report of this bug
          {row.issue ? (
            <>
              :{" "}
              <Link href={row.issue} external size="inherit" className="prose-link">
                issue #{row.issue.split("/").at(-1)}
              </Link>
            </>
          ) : null}
          .
        </Text>
      ) : (
        <Text as="p" variant="caption" tone="secondary">
          Written from the engine's own record, which holds nothing of your company's.{" "}
          <Link href={issuesAbout(row.fingerprint)} external size="caption" className="prose-link">
            See whether somebody has reported it
          </Link>{" "}
          first: one bug has the same fingerprint on every engine.
          {inert === "development" || inert === "modified"
            ? " This isn't an official build, so check too that the bug isn't in a change of your own."
            : ""}
        </Text>
      )}
      {sent && keptIssue(about) === null ? null : (
        <IssueDraft about={about} topic={row.title} draft={defectDraft(row)} />
      )}
    </>
  );
}
