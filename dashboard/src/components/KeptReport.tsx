/**
 * A crash the engine kept rather than sent, and how to report it privately:
 * anybody who could reach the code it crashed in might crash every server the same
 * way, so it goes to the Crewlet team through GitHub's private report, never a
 * public issue. Settings › Diagnostics and the Advisor's finding both show it.
 */

import { Callout, CodeBlock, CopyButton, Link } from "@crewlethq/ui";
import { PRIVATE_REPORT } from "~/lib/issueDraft.ts";

/** A report as a person reads and copies it. */
export function reportText(payload: unknown): string {
  return JSON.stringify(payload, null, 2);
}

export function KeptReport({ payload }: { payload: unknown }) {
  return (
    <div className="col gap-2">
      <Callout variant="warning" title="This crash wasn't sent">
        It happened in code that people outside your company can reach, so a public issue could show
        them how to crash your engine. Copy the report and paste it into a private report to the
        Crewlet team.
      </Callout>
      <div className="row gap-2">
        <CopyButton
          text={() => reportText(payload)}
          label="Copy the report"
          copiedLabel="Copied"
          copiedMessage="The report is on your clipboard"
          failedMessage="Your browser didn't allow copying. Select the report below and copy it"
        />
        <Link href={PRIVATE_REPORT} external size="inherit">
          Report privately on GitHub
        </Link>
      </div>
      <CodeBlock
        plain
        selectable
        language="json"
        label="The report, as it was kept"
        code={reportText(payload)}
      />
    </div>
  );
}
