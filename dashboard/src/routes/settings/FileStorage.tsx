/**
 * Settings › File storage: where the company's files are kept, and what the
 * object store's collector last found. A page of its own in Settings' Engine
 * group; it was a card on Nodes, under the lease tables, where nobody looking
 * for the company's files would think to scroll.
 *
 * READ FROM THE FLEET'S RECORDS, never this node: where the files are is what
 * the whole fleet is told and how far it has come to that, changed here as on
 * the page of its settings (`FilesRow`); and the collector is one duty that
 * moves between data nodes and records each pass in the coordination store,
 * so its card says the same thing whichever node served the screen, and names
 * the node that ran the pass.
 *
 * AND WHAT THE COMPANY HOLDS AGAINST ITS QUOTAS: the artifacts' files, their
 * count and the datastores' footprint against `artifacts.limits`, the plan's
 * quotas in each node's file. They were the foot of Artifacts › All, a
 * gallery, where they were the one block about the engine's storage rather
 * than about artifacts a reader opens; the gallery keeps a related row here.
 */

import { useCallback, type ReactNode } from "react";
import {
  Callout,
  Card,
  EmptyState,
  EmptyValue,
  InlineCode,
  Link,
  Meter,
  NoticeList,
  PageNote,
  SettingsTable,
  Skeleton,
  StatCard,
  StatGroup,
  TableDateCell,
  TableTextCell,
} from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { DatabaseGlyph, ServerGlyph } from "@crewlethq/icons/glyphs";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { RelatedRow } from "~/app/frame/RelatedRow.tsx";
import { AgoTime } from "~/components/AgoTime.tsx";
import { QueryState } from "~/components/common.tsx";
import { useNow } from "~/lib/clock.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { FilesRow } from "./FilesRow.tsx";
import { FLEET_POLL_MS } from "./useFleet.ts";
import { useFleetSettings } from "./useFleetSettings.ts";

import { fmtBytes, fmtCount, fmtDate, fmtSetting, plural, tsKey } from "~/lib/format.ts";
import {
  OBJECT_AUDIT_INTERVAL_SECONDS,
  OBJECT_COLLECT_INTERVAL_SECONDS,
} from "~/contract/fleet.ts";
import { BROKER } from "~/lib/fleetFiles.ts";
import { fleetSettingsLink } from "~/lib/fleetSettingsLink.ts";
import type {
  FleetObjects,
  ObjectAudit,
  ObjectCollect,
  ObjectFindings,
  ObjectsHeld,
  ReportedObjects,
} from "~/protocol/index.ts";

/**
 * What a collection did, in a line.
 *
 * AN EMPTY PASS SAYS SO in a sentence of its own: "Deleted 0 objects that no
 * file names, of 0 stored" counted nothing twice in a clause a reader had to
 * parse to learn that nothing happened.
 */
export function collectSummary(c: ObjectCollect): string {
  if (c.error) return `Stopped: ${c.error}`;
  if (c.completed && !c.skipped && c.deleted === 0 && c.abandoned === 0 && c.kept === 0) {
    return c.listed === 0
      ? "Nothing is stored yet, so there was nothing to remove"
      : `Nothing to remove among ${plural(c.listed, "stored object")}`;
  }
  const deleted = c.held
    ? `Kept ${plural(c.kept, "object")} no file uses`
    : `Removed ${plural(c.deleted, "object")} no file uses`;
  const of = `of ${fmtCount(c.listed)} stored (${fmtCount(c.aged)} past the day's grace)`;
  // A PASS THAT STOPPED JUDGING KEEPS ITS COUNTS: what it deleted before it
  // met an estate it could not read whole is gone, and saying "deleted
  // nothing" would tell the operator otherwise.
  if (c.skipped) return `${deleted}, then stopped: ${c.skipped}`;
  const tidied = c.abandoned > 0 ? `abandoned ${plural(c.abandoned, "unfinished upload")}` : "";
  const done = c.completed ? `${deleted}, ${of}` : `${deleted} before it stopped, ${of}`;
  return tidied ? `${done}; ${tidied}` : done;
}

/** What the last audit to run to its end found, in a line. */
export function auditSummary(f: ObjectFindings): string {
  const asked = `${fmtCount(f.referenced)} named`;
  const lost =
    f.missing === 0 && f.damaged === 0 && f.unanswered === 0
      ? "none missing"
      : [
          f.missing > 0 ? `${fmtCount(f.missing)} missing` : "",
          f.damaged > 0 ? `${fmtCount(f.damaged)} damaged` : "",
          f.unanswered > 0 ? `${fmtCount(f.unanswered)} unanswered` : "",
        ]
          .filter(Boolean)
          .join(", ");
  // AN INCOMPLETE AUDIT'S COUNT IS A FLOOR, and says so: the estate it read
  // was missing a record that may name more.
  return f.completed ? `${asked}, ${lost}` : `${asked} so far, at least ${lost}`;
}

/**
 * The audit row: what the last whole audit found, and — beside it, never in
 * its place — an attempt that failed after it.
 */
export function auditRow(a: ObjectAudit): string {
  if (!a.found) return a.error ? `Stopped: ${a.error}` : "";
  const found = auditSummary(a.found);
  return a.error && a.at > a.found.at ? `${found} (a later audit stopped: ${a.error})` : found;
}

/** Why nothing is deleted while another company's collector works in the same place, or did not long ago. */
function HeldUp({ held }: { held: ObjectsHeld }) {
  if (held.beside) {
    return (
      <Callout variant="warning" role="status" title="Another company uses the same storage">
        It may be a copy of this one, and was last there <AgoTime value={held.left} />. Neither
        deletes any files until one of them has a bucket or a prefix of its own.
      </Callout>
    );
  }
  return (
    <Callout
      variant="info"
      role="status"
      title={`No files are deleted until ${fmtDate(held.until)}`}
    >
      Another company used this storage until {fmtDate(held.left)}, or this one did before it was
      restored from a backup. What no file here uses may still be needed there.
    </Callout>
  );
}

/** One row of the passes grid. */
interface PassRow {
  pass: string;
  at?: string;
  result: string;
  cadence: string;
}

/**
 * How often a pass runs, in words, from the engine's interval: "hourly",
 * "daily", or "every N hours" for anything else.
 */
export function cadenceWords(seconds: number): string {
  if (seconds === 3_600) return "hourly";
  if (seconds === 86_400) return "daily";
  return `every ${fmtSetting(seconds)}`;
}

function passRows(r: ReportedObjects): PassRow[] {
  return [
    {
      pass: "Collection",
      at: r.collect?.at,
      result: r.collect ? collectSummary(r.collect) : "",
      cadence: cadenceWords(OBJECT_COLLECT_INTERVAL_SECONDS),
    },
    {
      pass: "Audit",
      at: r.audit?.found?.at ?? r.audit?.at,
      result: r.audit ? auditRow(r.audit) : "",
      cadence: cadenceWords(OBJECT_AUDIT_INTERVAL_SECONDS),
    },
  ];
}

/**
 * The object store's collector: its last collection and audit.
 *
 * FILES THAT CANNOT BE READ ARE WHAT AN OPERATOR OPENS THIS FOR. Each is a
 * file whose bytes the store lost, holds wrong or will not answer for, after
 * acknowledging them, so the page names the first of them (the ones to
 * restore from a backup) from the last audit to run to its end, which an
 * audit that failed after it does not clear.
 *
 * Each state the engine names apart renders apart: a record the store would
 * not give up is not a fleet whose collector has not run.
 */
export function FileStoragePage() {
  const now = useNow();
  const { last, unread, reload } = useFleetSettings();
  const reread = useCallback(() => reload({ quiet: true }), [reload]);
  const { data, loading, error, refusal } = useQuery("fleet", undefined, {
    pollMs: FLEET_POLL_MS,
  });
  return (
    <>
      <PageNote>
        Where the company&rsquo;s files are kept, the collector&rsquo;s last passes and the storage
        quotas.
      </PageNote>
      {/* A CARD NAMED BY ITS SUBJECT, as the passes' is: titled by the page's own
          name it said that twice. */}
      <Card padding="none">
        <Card.Header icon={<DatabaseGlyph size="sm" />} count={1}>
          <Card.Title id="file-storage-store">Where files are kept</Card.Title>
        </Card.Header>
        {last ? (
          <SettingsTable aria-labelledby="file-storage-store">
            <FilesRow label="Store" said={last} unread={unread} reread={reread} />
          </SettingsTable>
        ) : (
          <Card.Body padding="md">
            {unread ? (
              <Callout variant="warning" role="status">
                <span>{unread}</span>
              </Callout>
            ) : (
              <Skeleton variant="text" rows={1} label="Loading where files are kept" />
            )}
          </Card.Body>
        )}
      </Card>
      <QueryState error={error} refusal={refusal} loading={loading && !data}>
        {data && <FileStorage objects={data.objects} now={now} />}
      </QueryState>
      <StorageQuotas />
      {last?.files?.in === BROKER && (
        <RelatedRow
          {...fleetSettingsLink("store.objects.nats_max_bytes")}
          icon={<ServerGlyph size="sm" />}
          title="Room for files"
          description="How much the fleet’s own bucket may hold, set for all nodes at once."
        />
      )}
    </>
  );
}

/**
 * The collector's passes, as a card headed by what it lists, and by the node
 * that ran the last of them once the fleet's record names one.
 */
function PassesCard({ node, children }: { node?: string; children: ReactNode }) {
  return (
    <Card padding="none">
      <Card.Header
        subtitle={
          node ? (
            <>
              {/* INLINE, as the subtitle is one line: the table's key cell is a
                  block and broke the node onto a line of its own. */}
              Last run by{" "}
              <Link href={href(["settings", "nodes", node])} className="mono">
                {node}
              </Link>
            </>
          ) : undefined
        }
      >
        <Card.Title>Collector passes</Card.Title>
      </Card.Header>
      {children}
    </Card>
  );
}

/** How often the quotas are read again: they move with uploads, slowly. */
const QUOTAS_POLL_MS = 60_000;

/**
 * The company's artifacts and datastores against the plan's quotas, each a
 * figure over its ceiling with a bar under it, and the key that sets it.
 *
 * THE COUNT IS THE COMPANY'S, not any listing's: it holds every artifact the
 * quota is charged for, the ones in anybody's trash until they are deleted for
 * good and the private ones no listing shows, so the card says so.
 *
 * NOTHING ON A READ THAT DID NOT ANSWER: a quota with no reading is not a
 * company holding nothing, and the page above already says what failed.
 */
function StorageQuotas() {
  const artifacts = useQuery("artifact_usage", undefined, { pollMs: QUOTAS_POLL_MS });
  const data = useQuery("artifact_data_usage", undefined, { pollMs: QUOTAS_POLL_MS });
  const a = artifacts.data;
  const d = data.data;
  if (artifacts.error || data.error || !a || !d) return null;
  const quotas = [
    {
      key: "artifacts.limits.company_bytes",
      label: "Artifact files",
      value: a.usage.bytes,
      max: a.limits.company_bytes,
      used: fmtBytes(a.usage.bytes),
      of: `of ${fmtBytes(a.limits.company_bytes)}`,
    },
    {
      key: "artifacts.limits.artifacts",
      label: "Artifacts",
      value: a.usage.artifacts,
      max: a.limits.artifacts,
      used: fmtCount(a.usage.artifacts),
      of: `of ${fmtCount(a.limits.artifacts)}`,
    },
    {
      key: "artifacts.limits.data_bytes",
      label: "Datastores",
      value: d.usage.footprint,
      max: d.data_bytes,
      used: fmtBytes(d.usage.footprint),
      of: `of ${fmtBytes(d.data_bytes)}`,
    },
  ];
  return (
    <Card padding="none">
      <Card.Header subtitle="Every version of every artifact, private ones and the trash included">
        <Card.Title>Storage quotas</Card.Title>
      </Card.Header>
      <StatGroup columns={3}>
        {quotas.map((quota) => (
          <StatCard
            key={quota.key}
            label={quota.label}
            value={quota.used}
            unit={quota.of}
            trendPlacement="below"
            trend={
              <Meter
                hideLabel
                size="compact"
                label={quota.label}
                value={quota.value}
                max={quota.max}
                valueText={`${quota.used} ${quota.of}`}
              />
            }
          />
        ))}
      </StatGroup>
    </Card>
  );
}

export function FileStorage({ objects, now }: { objects?: FleetObjects; now: number }) {
  // NO RECORD IS NOT AN EMPTY STORE: the node that answered keeps no record
  // of the company's files (one running no company), and says so.
  if (!objects) {
    return (
      <Card>
        <EmptyState
          size="compact"
          icon={<DatabaseGlyph size="xl" />}
          title="No record of the company's files"
          description="This node keeps none, so there is nothing to show yet."
        />
      </Card>
    );
  }
  if (objects.state !== "reported") {
    return (
      <PassesCard>
        <Card.Body padding="md">
          {objects.state === "unavailable" ? (
            <Callout variant="warning" role="alert">
              <span>Couldn’t read the collector’s last report. Files are unaffected.</span>
            </Callout>
          ) : (
            <EmptyState
              size="compact"
              icon={<DatabaseGlyph size="xl" />}
              title="No collection yet"
              description="The first pass runs within a minute of a data node starting."
            />
          )}
        </Card.Body>
      </PassesCard>
    );
  }

  const reported = objects;
  const found = reported.audit?.found;
  const lost = (found?.missing ?? 0) + (found?.damaged ?? 0) + (found?.unanswered ?? 0);
  const shown = found?.missing_files ?? [];
  return (
    <PassesCard node={reported.node}>
      {lost > 0 && (
        <Card.Body padding="md">
          <Callout variant="danger" role="alert" title={`${plural(lost, "file")} can’t be read`}>
            Missing, damaged or unanswered by the store. Check its health, then restore{" "}
            {lost === 1 ? "it" : "them"} from a backup or upload {lost === 1 ? "it" : "them"} again.
            <NoticeList
              notices={shown.map((m) => ({
                key: m.object,
                subject: <InlineCode>{m.named_by}</InlineCode>,
                title: `${m.finding} · ${m.object}`,
              }))}
            />
          </Callout>
        </Card.Body>
      )}
      {reported.collect?.held && (
        <Card.Body padding="md">
          <HeldUp held={reported.collect.held} />
        </Card.Body>
      )}
      {reported.collect?.sweep_error && (
        <Card.Body padding="md">
          <Callout variant="warning" role="status">
            <span>
              Unfinished uploads couldn’t be cleared: {reported.collect.sweep_error}.
              {reported.backend.startsWith("s3:") && (
                <>
                  {" "}
                  This needs <InlineCode>s3:ListBucketMultipartUploads</InlineCode> and{" "}
                  <InlineCode close=".">s3:AbortMultipartUpload</InlineCode>
                </>
              )}
            </span>
          </Callout>
        </Card.Body>
      )}
      <DataGrid<PassRow>
        name="file-storage"
        rows={passRows(reported)}
        rowKey={(r) => r.pass}
        columns={[
          {
            key: "pass",
            header: "Pass",
            shrink: true,
            sortValue: (r) => r.pass,
            cell: (r) => <TableTextCell>{r.pass}</TableTextCell>,
          },
          {
            key: "at",
            align: "right",
            header: "Last ran",
            shrink: true,
            // A PASS THAT HAS NOT RUN has no instant, and sorts last.
            sortValue: (r) => (r.at ? tsKey(r.at) : null),
            cell: (r) => <TableDateCell value={r.at} now={now} />,
          },
          {
            key: "result",
            header: "Found",
            // THE SENTENCE WRAPS rather than being cut: it is the answer the
            // page is for, and at 1024 it read half of itself.
            cell: (r) =>
              r.result ? (
                <span className="t-body">{r.result}</span>
              ) : (
                <EmptyValue label="Not run yet" />
              ),
          },
          {
            key: "cadence",
            header: "Runs",
            shrink: true,
            cell: (r) => <TableTextCell>{r.cadence}</TableTextCell>,
          },
        ]}
      />
    </PassesCard>
  );
}
