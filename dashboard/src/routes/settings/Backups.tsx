/**
 * Settings › Backups & retention: what this fleet has backed up, a backup you
 * can take, the state log's domains, what is holding each one's trim, and every
 * node's place in it.
 *
 * `#/settings/backups` is the panels, and `#/settings/backups/{domain}` one
 * domain's page. Domains live ONLY under this segment, one level down, which
 * is what lets a domain be called anything: the fleet page used to hold nodes
 * and domains under one segment and tell them apart by the tail's length.
 *
 * # Three records, because they answer three questions
 *
 * The fleet's register holds each node's NEWEST point and the operator's
 * newest acknowledgement of each log — each log's trim reads the newest of them
 * that covers it, marked here by the policy the trim takes. It cannot say
 * that last night's copy failed or that three were taken this week, so the
 * history is the second record: what every backup, a schedule's or a person's, and
 * every test restore leaves on the node that ran it, failures included, for as far
 * back as the event log reads — the span the engine reports as
 * `event_history_seconds`, never a number written here. And neither says when the
 * next is due, why the one that was due is not there, when one was last shown to
 * restore, or whether any has left its node: each node's own schedule does.
 * `backups` answers all three; none is derived from another here.
 */

import { useState } from "react";
import { uiletTone } from "~/ui/primitives.tsx";
import { href, useParam } from "~/app/router.tsx";
import {
  Button,
  Callout,
  Card,
  EMPTY_VALUE,
  EmptyValue,
  InlineCode,
  SettingsTable,
  Skeleton,
  Stack,
  StatCard,
  StatGroup,
  Tag,
  TableKeyCell,
  TableDateCell,
  TableNumberCell,
  TableStatusCell,
  TableTextCell,
} from "@crewlethq/ui";
import { DatabaseGlyph, PlusGlyph, ServerGlyph } from "@crewlethq/icons/glyphs";
import { QueryState } from "~/components/common.tsx";
import { CoverageNote } from "~/components/CoverageNote.tsx";
import { missingFrom } from "~/lib/coverage.ts";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { RelatedRow } from "~/app/frame/RelatedRow.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";

import { fleetSettingsLink } from "~/lib/fleetSettingsLink.ts";
import { useEngineHealth } from "~/lib/store-hooks.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useNow } from "~/lib/clock.ts";
import {
  eventHistorySpan,
  fmtBytes,
  fmtDateTime,
  fmtExact,
  fmtSetting,
  inTime,
  plural,
  relTime,
} from "~/lib/format.ts";
import { useViewer } from "~/lib/viewer.ts";
import { ADMIN, needsWords } from "~/lib/access.ts";
import { throughOf } from "~/lib/attribution.ts";
import { Credential } from "~/components/Credential.tsx";
import { useSeatOf, writerOf, WriterCell } from "./Audit.tsx";
import { marked } from "~/ui/Problems.tsx";
import {
  TAKE_BACKUP,
  backupStanding,
  backupTrouble,
  copyTrouble,
  coverWords,
  oldestRead,
  OWNER_KIND_WORDS,
  POLICY_LABELS,
  runOutcome,
  suggestDir,
  testTrouble,
} from "~/lib/backups.ts";

import type {
  BackupNodeRow,
  BackupPointRow,
  BackupRunRow,
  BackupsAnswer,
} from "~/contract/backups.ts";
import { RetentionPanels, RetentionStatus } from "./Retention.tsx";
import { useRetentionReport } from "./retentionReport.ts";
import { DomainScreen } from "./Domain.tsx";
import { TakeBackupDialog } from "./TakeBackupDialog.tsx";

/** A minute, the retention document's own cadence and a schedule's own: it looks
 *  at its disk that often, and a copy this page took re-reads the answer the
 *  moment it lands. */
const BACKUPS_POLL_MS = 60_000;

export function Backups({ domain }: { domain?: string }) {
  const health = useEngineHealth();
  // A LINK THAT ASKS FOR A BACKUP opens the dialog that takes one, so the
  // notice's "Take a backup" is that gesture rather than a page to look for it
  // on; closing it drops the ask from the address.
  const [take, setTake] = useParam("take", "");
  const [opened, setOpened] = useState(false);
  const taking = opened || take === TAKE_BACKUP;
  const setTaking = (open: boolean) => {
    setOpened(open);
    if (!open && take !== "") setTake("");
  };
  const viewer = useViewer();
  // THE ENGINE DECIDES WHO READS THIS, and the refusal it answers is drawn
  // with the grant that would have admitted the reader: a page that guessed
  // from a credential's shape decided for a person the engine had not asked
  // about. The button alone reads the viewer, because a press the engine will
  // refuse is one to say no to before it is made.
  const page = domain === undefined;
  const backups = useQuery("backups", undefined, { pollMs: BACKUPS_POLL_MS, enabled: page });
  // THE RETENTION REPORT IS ASKED ONCE FOR THE PAGE, and only of an admin,
  // whom the engine decides it on: the alarms leading the page and the panels
  // under them read this one answer, and asking for anybody else would refuse
  // on every poll and paint the screen red for a reader who simply does not
  // operate the fleet, under the backups' own refusal that already names the
  // access.
  const retention = useRetentionReport(page && viewer.admin);
  const refused =
    !viewer.loading && !viewer.admin ? needsWords("Taking a backup", [ADMIN]) : undefined;
  if (domain !== undefined) return <DomainScreen key={domain} name={domain} />;
  const node = health?.node;
  const schedule = backups.data?.nodes.find((n) => n.node === node)?.schedule ?? undefined;
  return (
    <>
      <PageActions>
        <Button
          variant="primary"
          size="small"
          leadingIcon={<PlusGlyph />}
          disabledReason={refused}
          title={refused}
          onClick={() => setTaking(true)}
        >
          Take a backup
        </Button>
      </PageActions>
      {/* WHAT IS WRONG LEADS: the alarms, each once with the logs it stands
          on, and the backup they ask for one press away in the bar. */}
      <RetentionStatus retention={retention} />
      <QueryState
        error={backups.error}
        refusal={backups.refusal}
        detail={backups.detail ?? undefined}
        loading={backups.loading && !backups.data}
      >
        {backups.data ? (
          <BackupRecord answer={backups.data} owner={retention.data?.backup_owner} />
        ) : (
          <Skeleton variant="text" rows={4} label="Loading the backups" />
        )}
      </QueryState>
      <RetentionPanels thisNode={node} retention={retention} />
      {retention.data && (
        <RelatedRow
          {...fleetSettingsLink()}
          icon={<ServerGlyph size="sm" />}
          title="Log sizes"
          description="How much each log may hold, set for all nodes at once."
        />
      )}
      {taking && !refused && (
        <TakeBackupDialog
          node={node}
          scheduled={schedule?.dir}
          // NOTHING IS OFFERED WHERE A SCHEDULE RUNS: the node's last copy is
          // that schedule's, and a directory beside it is one the schedule
          // neither counts nor removes.
          suggested={
            schedule
              ? ""
              : suggestDir(
                  backups.data?.points ?? [],
                  node,
                  new Date(),
                  (backups.data?.history ?? []).filter((r) => r.node === node).map((r) => r.dir),
                )
          }
          onClose={() => setTaking(false)}
          onTaken={() => backups.refetch()}
        />
      )}
    </>
  );
}

/**
 * The register's points, each node's schedule and the history, with the figures
 * above them.
 *
 * NOTHING BACKED UP IS SAID ONCE, by the figure. The register's list and the
 * history each
 * drew an empty state of their own when there was nothing at all, three ways
 * of saying "no backup" beside the alarm that already says it; they are drawn
 * once there is something to list, or when a node's history could not be
 * read, which is a gap the empty figure cannot speak for.
 */
export function BackupRecord({
  answer,
  owner,
}: {
  answer: BackupsAnswer;
  /** Whose job the backups are (`retention.backup_owner`), where somebody is named. */
  owner?: string;
}) {
  const now = useNow();
  const seatOf = useSeatOf();
  // HOW FAR BACK THE HISTORY READS, as the engine reported it: the history is
  // an event-log read, floored where the log is (`store.EventHistory`).
  const historySeconds = useEngineHealth()?.event_history_seconds;
  const span = eventHistorySpan(historySeconds);

  const read = oldestRead(answer.points);
  // THE BACKUPS ALONE, as the figure's label says: a test restore is of one of them,
  // and is counted beside them only where it found one no restore would take.
  const taken = answer.history.filter((r) => r.kind !== "test");
  const failed = taken.filter((r) => r.outcome === "failed").length;
  const refused = answer.history.filter((r) => r.refused).length;
  const runs = `${taken.length}${answer.more ? "+" : ""}`;
  const unread = missingFrom([answer.coverage]);
  const nothingYet =
    answer.points.length === 0 &&
    answer.history.length === 0 &&
    unread.nodes.length === 0 &&
    !unread.incomplete;

  return (
    <>
      <Card padding="none">
        <StatGroup columns={2}>
          <StatCard
            // THE OLDEST POINT ANY LOG'S TRIM READS, not the newest: each log
            // is trimmed against the newest counted backup that covers it, so
            // there is one such point per log under `operator`, and the one
            // that matters is the stalest — it is the log the backup-age alarm
            // names first. The freshest hid a log days past its
            // acknowledgement behind another acknowledged a minute ago.
            label="Oldest backup in use"
            value={read ? relTime(read.point.taken_at, now) : EMPTY_VALUE}
            sub={
              read
                ? `${read.point.kind === "operator" ? "acknowledged by an operator" : read.point.owner}${
                    read.point.bytes != null ? ` · ${fmtBytes(read.point.bytes)}` : ""
                  }${read.of > 1 ? ` · oldest of ${read.of}` : ""}`
                : "none yet"
            }
          />
          <StatCard
            label="Backup runs"
            value={runs}
            // THE SPAN THE COUNT ACTUALLY COVERS. A history that filled its
            // page stops short of the event window, so its failures are the
            // newest page's rather than the whole window's.
            sub={`${failed ? `${failed} failed` : "none failed"}${
              refused ? ` · ${refused} failed ${refused === 1 ? "its" : "their"} test` : ""
            } · ${
              answer.more
                ? `in the newest ${plural(answer.history.length, "entry", "entries")}`
                : `in ${span}`
            }`}
          />
        </StatGroup>
      </Card>

      {answer.nodes.length > 0 && <BackupSchedules nodes={answer.nodes} />}

      <Card padding="none">
        <Card.Header icon={<DatabaseGlyph size="sm" />} count={owner ? 2 : 1}>
          <Card.Title id="backup-policy">Backup policy</Card.Title>
        </Card.Header>
        <SettingsTable aria-labelledby="backup-policy">
          <SettingsTable.Row label="Backups that count" source="Node configuration file">
            {POLICY_LABELS[answer.policy] ?? answer.policy}
          </SettingsTable.Row>
          {/* ONLY WHERE SOMEBODY IS NAMED: nodes that back themselves up need
              no one to, and the alarm asks for a name where one is owed. */}
          {owner && (
            <SettingsTable.Row label="Backup owner" source="Node configuration file">
              {owner}
            </SettingsTable.Row>
          )}
        </SettingsTable>
      </Card>

      {!nothingYet && (
        <>
          <Card padding="none">
            <Card.Header count={answer.points.length}>
              <Card.Title>Newest per node and log</Card.Title>
            </Card.Header>
            <DataGrid<BackupPointRow>
              name="points"
              rows={answer.points}
              // OWNER AND REACH, because the owner alone is not a row's
              // identity: the operator holds one acknowledgement per log, all
              // under one owner, and a node's single row is told apart by its
              // owner anyway.
              rowKey={(p) => `${p.owner}/${p.covers.map((c) => c.stream).join(",")}`}
              defaultSort="-taken"
              empty={{
                title: "Nothing has been backed up",
                // A COMMAND IS CODE, as it is everywhere else on these screens;
                // in prose `crewlet backup` read as two words of the hint.
                hint: (
                  <>
                    Take one from this page, or run{" "}
                    <InlineCode close=".">crewlet backup</InlineCode>
                  </>
                ),
                icon: "database",
              }}
              columns={[
                {
                  key: "owner",
                  header: "Owner",
                  phoneLead: true,
                  sortValue: (p) => p.owner,
                  cell: (p) =>
                    p.kind === "node" ? (
                      <TableKeyCell value={p.owner} href={href(["settings", "nodes", p.owner])} />
                    ) : (
                      <span className="muted">{OWNER_KIND_WORDS.operator}</span>
                    ),
                },
                {
                  key: "taken",
                  align: "right",
                  header: "Taken",
                  shrink: true,
                  sortValue: (p) => p.taken_at,
                  cell: (p) => <TableDateCell value={p.taken_at} now={now} />,
                },
                {
                  key: "dir",
                  header: "Directory",
                  sortValue: (p) => p.dir ?? "",
                  cell: (p) =>
                    p.dir ? (
                      <span className="mono truncate" title={p.dir}>
                        {p.dir}
                      </span>
                    ) : (
                      <EmptyValue label="An acknowledgement names no directory" />
                    ),
                },
                {
                  key: "size",
                  header: "Size",
                  align: "right",
                  shrink: true,
                  // ABSENT RATHER THAN ZERO: an acknowledgement asserts a copy the
                  // engine never saw, and a 0 would read as an empty one.
                  sortValue: (p) => p.bytes ?? null,
                  cell: (p) =>
                    p.bytes == null ? (
                      <EmptyValue label="The engine never saw this copy" />
                    ) : (
                      <span className="t-num t-caption">{fmtBytes(p.bytes)}</span>
                    ),
                },
                {
                  key: "covers",
                  header: "Covers",
                  optional: true,
                  sortValue: (p) => p.covers.length,
                  cell: (p) => (
                    <span className="t-caption" title={p.covers.map(coverWords).join("\n")}>
                      {plural(p.covers.length, "log")}
                    </span>
                  ),
                },
                {
                  key: "trim",
                  header: "Trim",
                  shrink: true,
                  sortValue: (p) => (p.newest ? 2 : p.counted ? 1 : 0),
                  cell: (p) => <TrimCell point={p} />,
                },
              ]}
            />
          </Card>

          <Card padding="none">
            <Card.Header count={answer.history.length} subtitle="Newest first">
              <Card.Title>Backup history</Card.Title>
            </Card.Header>
            <CoverageNote
              coverage={[answer.coverage]}
              what="this history"
              lost={{
                one: "The backups it took are not here",
                many: "The backups they took are not here",
              }}
            />
            <DataGrid<BackupRunRow>
              name="history"
              rows={answer.history}
              rowKey={(r) => r.id}
              defaultSort="-at"
              // A TEST NOBODY COULD RUN is no failure of the backup it was to read.
              isFailed={(r) => runOutcome(r).tone === "critical"}
              // WHY A NODE'S OWN CAME TO NOTHING, which nobody was there to be told;
              // whoever asked for a backup was, as it was refused.
              rowAccessory={(r) =>
                r.kind !== "asked" && r.outcome === "failed" ? (
                  <Callout variant={runOutcome(r).tone === "critical" ? "danger" : "warning"}>
                    <span>{r.summary}</span>
                  </Callout>
                ) : null
              }
              loadedNote={
                answer.more
                  ? `Newest ${answer.history.length}. Older ones are in the event log.`
                  : undefined
              }
              empty={{
                size: "inline",
                title: `No backup was taken in ${span}`,
                hint: "Older backups still count above.",
              }}
              columns={[
                {
                  key: "at",
                  align: "right",
                  header: "When",
                  shrink: true,
                  sortValue: (r) => r.at,
                  cell: (r) => <TableDateCell value={r.at} now={now} />,
                },
                {
                  key: "node",
                  header: "Node",
                  shrink: true,
                  sortValue: (r) => r.node ?? "",
                  cell: (r) =>
                    r.node ? (
                      <TableKeyCell value={r.node} href={href(["settings", "nodes", r.node])} />
                    ) : (
                      <EmptyValue label="The node was not recorded" />
                    ),
                },
                {
                  key: "who",
                  header: "Who",
                  // WHO AND WITH WHAT, apart (`iam.ActorFor`): the person or
                  // seat that asked, drawn as every audit trail draws a
                  // writer, and the credential they asked through where it
                  // names something else.
                  sortValue: (r) => r.actor,
                  cell: (r) =>
                    r.kind === "asked" ? (
                      <WriterCell
                        writer={writerOf({ actor: r.actor, actorKind: r.actor_kind ?? "" }, seatOf)}
                      />
                    ) : (
                      <TableTextCell>On schedule</TableTextCell>
                    ),
                },
                {
                  key: "through",
                  header: "Through",
                  shrink: true,
                  drop: 1,
                  sortValue: (r) => throughOf(r.actor, r.operator_id),
                  cell: (r) => {
                    const through = throughOf(r.actor, r.operator_id);
                    return through ? (
                      <Credential through={through} />
                    ) : (
                      <EmptyValue
                        label={r.kind === "asked" ? "Their own" : "Nobody asked for it"}
                      />
                    );
                  },
                },
                {
                  key: "dir",
                  header: "Directory",
                  sortValue: (r) => r.dir,
                  cell: (r) => (
                    <span className="mono truncate" title={r.dir}>
                      {r.dir}
                    </span>
                  ),
                },
                {
                  key: "outcome",
                  header: "Outcome",
                  shrink: true,
                  phoneLead: true,
                  sortValue: (r) => runOutcome(r).label,
                  cell: (r) => {
                    const { label, title, tone } = runOutcome(r);
                    return (
                      <TableStatusCell
                        glyph={r.outcome === "applied" ? "●" : "✕"}
                        label={label}
                        title={title}
                        tone={uiletTone(tone)}
                      />
                    );
                  },
                },
              ]}
            />
          </Card>
        </>
      )}
    </>
  );
}

/**
 * Each node's own schedule: how it stands, when it next takes one, what it holds and
 * when one of them was last shown to restore. A node that owes one it could not take,
 * or whose newest failed its test, says why under its row with what to do, since
 * nothing else on the page does until the alarm or the Advisor has waited its time.
 */
function BackupSchedules({ nodes }: { nodes: BackupNodeRow[] }) {
  const now = useNow();
  return (
    <Card padding="none">
      <Card.Header count={nodes.length} subtitle="Each node that holds data backs itself up">
        <Card.Title>Backup schedule</Card.Title>
      </Card.Header>
      <DataGrid<BackupNodeRow>
        name="schedule"
        rows={nodes}
        rowKey={(n) => n.node}
        rowTone={(n) =>
          backupStanding(n).warns ||
          (n.schedule && (testTrouble(n.schedule, now) || copyTrouble(n.schedule, now)))
            ? "warning"
            : undefined
        }
        rowAccessory={(n) => {
          const troubles = n.schedule
            ? [
                backupTrouble(n.schedule, now),
                testTrouble(n.schedule, now)?.says,
                copyTrouble(n.schedule, now)?.says,
              ].filter((says) => says !== undefined)
            : [];
          // NOTHING TO SAY IS NO ROW: an empty stack would draw one.
          return troubles.length > 0 ? (
            <Stack gap={2}>
              {troubles.map((says) => (
                <Callout key={says} variant="warning" role="alert">
                  <span>{marked(says, "inherit")}</span>
                </Callout>
              ))}
            </Stack>
          ) : null;
        }}
        columns={[
          {
            key: "node",
            header: "Node",
            phoneLead: true,
            sortValue: (n) => n.node,
            cell: (n) => <TableKeyCell value={n.node} href={href(["settings", "nodes", n.node])} />,
          },
          {
            key: "standing",
            header: "Status",
            shrink: true,
            phoneLead: true,
            sortValue: (n) => backupStanding(n).label,
            cell: (n) => {
              const { label, warns } = backupStanding(n);
              return warns ? (
                <Tag variant="warning">{label}</Tag>
              ) : (
                <TableTextCell>{label}</TableTextCell>
              );
            },
          },
          {
            key: "next",
            align: "right",
            header: "Next",
            shrink: true,
            sortValue: (n) => n.schedule?.next ?? null,
            // `inTime`, as every column that reads forward: one whose moment has
            // come is due, never "3m ago".
            cell: (n) =>
              n.schedule && !n.schedule.taking ? (
                <span className="t-caption" title={fmtDateTime(n.schedule.next)}>
                  {inTime(n.schedule.next, now)}
                </span>
              ) : (
                <EmptyValue label={n.schedule ? "One is being taken" : "None is scheduled"} />
              ),
          },
          {
            key: "tested",
            align: "right",
            header: "Tested",
            shrink: true,
            sortValue: (n) => n.schedule?.test.passed ?? null,
            cell: (n) => {
              if (!n.schedule) return <EmptyValue label="None is scheduled" />;
              const trouble = testTrouble(n.schedule, now);
              if (trouble) return <Tag variant="warning">{trouble.label}</Tag>;
              return n.schedule.test.passed ? (
                <TableDateCell value={n.schedule.test.passed} now={now} />
              ) : (
                <TableTextCell>Not yet</TableTextCell>
              );
            },
          },
          {
            key: "copied",
            align: "right",
            header: "Copied",
            shrink: true,
            sortValue: (n) => n.schedule?.copies?.newest ?? null,
            cell: (n) => {
              if (!n.schedule) return <EmptyValue label="None is scheduled" />;
              const copies = n.schedule.copies;
              if (!copies) return <TableTextCell>No bucket</TableTextCell>;
              const trouble = copyTrouble(n.schedule, now);
              if (trouble) return <Tag variant="warning">{trouble.label}</Tag>;
              if (copies.copying) return <TableTextCell>Copying now</TableTextCell>;
              return copies.newest ? (
                <TableDateCell value={copies.newest} now={now} />
              ) : (
                <TableTextCell>Not yet</TableTextCell>
              );
            },
          },
          {
            key: "every",
            align: "right",
            header: "Every",
            shrink: true,
            drop: 1,
            sortValue: (n) => n.schedule?.interval_seconds ?? null,
            cell: (n) =>
              n.schedule ? (
                <span className="t-caption">{fmtSetting(n.schedule.interval_seconds)}</span>
              ) : (
                <EmptyValue label="None is scheduled" />
              ),
          },
          {
            key: "kept",
            align: "right",
            header: "Kept",
            shrink: true,
            drop: 2,
            sortValue: (n) => n.schedule?.kept ?? null,
            cell: (n) =>
              n.schedule ? (
                <TableNumberCell value={n.schedule.kept} format={fmtExact} />
              ) : (
                <EmptyValue label="None is scheduled" />
              ),
          },
          {
            key: "size",
            align: "right",
            header: "Size",
            shrink: true,
            sortValue: (n) => n.schedule?.bytes ?? null,
            cell: (n) =>
              n.schedule ? (
                <span className="t-num t-caption">{fmtBytes(n.schedule.bytes)}</span>
              ) : (
                <EmptyValue label="None is scheduled" />
              ),
          },
          {
            key: "dir",
            header: "Directory",
            sortValue: (n) => n.schedule?.dir ?? "",
            cell: (n) =>
              n.schedule ? (
                <span className="mono truncate" title={n.schedule.dir}>
                  {n.schedule.dir}
                </span>
              ) : (
                <EmptyValue label="None is scheduled" />
              ),
          },
          // WHERE SOME NODE HAS ONE: a company with no bucket is told so by every row's
          // Copied already.
          ...(nodes.some((n) => n.schedule?.copies)
            ? [
                {
                  key: "bucket",
                  header: "Bucket",
                  sortValue: (n: BackupNodeRow) => n.schedule?.copies?.where ?? "",
                  cell: (n: BackupNodeRow) => {
                    const copies = n.schedule?.copies;
                    return copies ? (
                      <span
                        className="mono truncate"
                        title={`${copies.where}, ${plural(copies.kept, "backup")} there`}
                      >
                        {copies.where}
                      </span>
                    ) : (
                      <EmptyValue label="Copied to no bucket" />
                    );
                  },
                },
              ]
            : []),
        ]}
      />
    </Card>
  );
}

/** Whether the trim reads a point, in the words that say why not. */
function TrimCell({ point: p }: { point: BackupPointRow }) {
  if (p.newest) {
    return (
      <Tag
        variant="success"
        title="The newest counted backup of at least one log it covers, which that log’s trim reads"
      >
        counted · newest
      </Tag>
    );
  }
  if (!p.verified) {
    return (
      <Tag variant="warning" title="Unverified, so it doesn’t count">
        not verified
      </Tag>
    );
  }
  if (p.counted) {
    return (
      <Tag appearance="outline" title="Every log it covers is read from a newer counted backup">
        counted
      </Tag>
    );
  }
  return (
    <Tag appearance="outline" title="Doesn’t count under the backup policy">
      not counted
    </Tag>
  );
}
