/**
 * Settings › Export: an administrator asks for one archive of the company
 * (its document, agents and their turns, pages, files, work, the chat rooms
 * every seat reads, and artifacts) and follows where it stands.
 *
 * THE LINK IS THE ASKER'S ALONE. Where the deployment runs a mail hook the
 * engine mails it to the address of whoever asked, and this page only says
 * so; where it runs none, the engine answers the link here to that person,
 * once the archive is ready, and to no other reader. The link opens the
 * archive for whoever holds it, so the page says to keep it to yourself.
 */

import { useState } from "react";
import {
  Button,
  Callout,
  Card,
  InlineCode,
  Skeleton,
  TableDateCell,
  useToast,
} from "@crewlethq/ui";
import { PackageGlyph } from "@crewlethq/icons/glyphs";
import { QueryState } from "~/components/common.tsx";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { useRest } from "~/lib/useRest.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtBytes } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useViewer } from "~/lib/viewer.ts";
import { ADMIN, needsWords } from "~/lib/access.ts";
import { rest } from "~/protocol/index.ts";
import {
  EXPORT_STATE_WORDS,
  FAILURE_WORDS,
  readExports,
  type ExportRow,
} from "~/lib/companyExport.ts";

/** Often enough to see a build end within a minute of it ending. */
const EXPORTS_POLL_MS = 15_000;

export function CompanyExport() {
  const toast = useToast();
  const viewer = useViewer();
  const exports = useRest("/exports", readExports, { pollMs: EXPORTS_POLL_MS });
  const [busy, setBusy] = useState(false);
  const refused =
    !viewer.loading && !viewer.admin ? needsWords("Exporting the company", [ADMIN]) : undefined;
  const building = exports.data?.exports.some((e) => e.state === "building") ?? false;

  async function start() {
    if (busy) return;
    setBusy(true);
    try {
      await rest.request("POST", "/exports", { body: {} });
      toast.show({
        variant: "success",
        title: "Export started",
        message: exports.data?.mailed
          ? "The link is mailed to your address once the archive is ready."
          : "Its link appears here once the archive is ready.",
      });
    } catch (err) {
      toast.failed(refusalText(err), { title: "No export was started" });
    } finally {
      setBusy(false);
      exports.reload();
    }
  }

  return (
    <>
      <PageActions>
        <Button
          variant="primary"
          size="small"
          leadingIcon={<PackageGlyph />}
          disabledReason={refused ?? (building ? "An export is being built" : undefined)}
          title={refused}
          onClick={() => void start()}
        >
          {busy ? "Starting…" : "Export the company"}
        </Button>
      </PageActions>
      <QueryState
        error={exports.code}
        refusal={exports.refusal}
        detail={exports.error?.detail || undefined}
        loading={exports.loading && !exports.data}
      >
        {exports.data ? (
          <>
            <Callout variant="neutral">
              {exports.data.mailed
                ? "The link to an export you ask for is mailed to your address once its archive is ready, and works for a week."
                : "The link to an export you ask for appears here, to you alone, once its archive is ready, and works for a week. Anyone holding it can download the archive: keep it to yourself."}{" "}
              Secrets, credentials and private conversations are never in an archive; its{" "}
              <InlineCode>manifest.json</InlineCode> lists what is left out and why.
            </Callout>
            <ExportList rows={exports.data.exports} />
          </>
        ) : (
          <Skeleton variant="text" rows={3} label="Loading the exports" />
        )}
      </QueryState>
    </>
  );
}

function ExportList({ rows }: { rows: ExportRow[] }) {
  const now = useNow();
  return (
    <Card padding="none">
      <Card.Header count={rows.length}>
        <Card.Title>Exports</Card.Title>
      </Card.Header>
      <DataGrid<ExportRow>
        name="exports"
        rows={rows}
        rowKey={(e) => e.id}
        defaultSort="-asked"
        empty={{
          title: "No export yet",
          hint: "Export the company to take its data out.",
          icon: "package",
        }}
        columns={[
          {
            key: "asked",
            header: "Asked",
            phoneLead: true,
            sortValue: (e) => e.requested_at,
            cell: (e) => <TableDateCell value={e.requested_at} now={now} />,
          },
          {
            key: "state",
            header: "State",
            sortValue: (e) => e.state,
            cell: (e) => (
              <span>
                {EXPORT_STATE_WORDS[e.state]}
                {e.failure ? `: ${FAILURE_WORDS[e.failure] ?? e.failure}` : ""}
              </span>
            ),
          },
          {
            key: "size",
            header: "Size",
            align: "right",
            shrink: true,
            sortValue: (e) => e.size_bytes,
            cell: (e) => <span className="t-num t-caption">{fmtBytes(e.size_bytes)}</span>,
          },
          {
            key: "archive",
            header: "Archive",
            sortValue: (e) => (e.link ? 1 : 0),
            cell: (e) =>
              e.link ? (
                <a className="prose-link" href={e.link} target="_blank" rel="noreferrer">
                  Open the download page
                </a>
              ) : e.yours && e.state === "ready" ? (
                <span className="muted">Mailed to you</span>
              ) : (
                <span className="muted">{e.yours ? "Yours" : "Another administrator’s"}</span>
              ),
          },
        ]}
      />
    </Card>
  );
}
