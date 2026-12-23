/**
 * `backups`: what this fleet has backed up — each node's newest point and the
 * operator's newest acknowledgement of each log, as the fleet's register holds
 * them and marked by the policy the trim takes; where each node's own schedule,
 * its test restores and its copies in a bucket stand, from its status record; and
 * every backup a schedule or a person had a node take and every test restore of one,
 * from the event log each node keeps, failures included.
 *
 * EXACTLY WHAT `internal/api/queries` SENDS — held there by
 * `TestTheBackupsScreenReadsWhatTheAnswerSends` in both directions, the unions
 * included.
 */

import type { Coverage } from "./coverage.ts";

/**
 * Who wrote a point. `node`: a node's own copy, announced when its manifest was
 * written — the owner is the node id. `operator`: `crewlet retention ack`, a
 * person's assertion that a copy has left the host, which the engine cannot see
 * for itself.
 */
export type BackupOwnerKind = "node" | "operator";

/**
 * What a history row came to. `applied`: the backup's manifest was written, or the
 * test restore passed. `failed`: there is no backup, or its test did not pass.
 */
type BackupOutcome = "applied" | "failed";

/**
 * Whose word the trim takes for what is backed up
 * (`stream.tracker_retention.backup_floor`): every data node's verified copy
 * (`engine`), or the operator's acknowledgement alone (`operator`).
 */
export type BackupPolicy = "engine" | "operator";

/**
 * Why the backup a node's schedule owes was not taken, or the test restore not run,
 * empty where it owes none. `busy`: a backup is running there. `behind`: the node is
 * catching up with the company's logs. `stopping`: it is on its way down. `no_room`:
 * its disk has no room for one, older backups counted. `failed`: the last one ended
 * in an error.
 */
export type BackupOwed = "" | "busy" | "behind" | "stopping" | "no_room" | "failed";

/** Where one node's own backup schedule stands, as of its last look at its disk. */
export interface BackupScheduleRow {
  /** Where its backups go, on that node's host. */
  dir: string;
  /** How old the newest may be before another is taken. */
  interval_seconds: number;
  /** How many finished ones it holds, and the bytes they take up. */
  kept: number;
  bytes: number;
  /** When the last of them began, null where there is none. */
  newest: string | null;
  /** When another may begin. */
  next: string;
  /** When the one being written now began, null while none is. */
  taking: string | null;
  owed: BackupOwed;
  /** When that was first so, null where none is owed. */
  since: string | null;
  /** The bytes a disk without the room wanted and had; `needs` 0 where nobody
   *  could say. */
  needs: number;
  free: number;
  test: BackupTestRow;
  /** Null on a node that copies its backups to no bucket. */
  copies: BackupCopiesRow | null;
}

/** Where one node's test restores of its backups stand: the newest is read back
 *  once a day, as a restore would. */
interface BackupTestRow {
  /** When the last one that passed ended, null where none has. */
  passed: string | null;
  /** When the backup began that the last one found no restore would take, null
   *  where it passed, and how many in a row have come to that. */
  refused: string | null;
  in_a_row: number;
  /** When one was first due that has not passed, null where none is. */
  since: string | null;
  /** Why it could not be run, with the bytes its disk wanted and had. */
  owed: BackupOwed;
  needs: number;
  free: number;
  /** The node's word that nothing shows its backups would restore: two in a row
   *  failed, or none has passed for a day since one was due. The Advisor's finding
   *  goes by it, and sends a person to this page. */
  unproven: boolean;
}

/** Where one node's copies of its backups in a bucket stand. */
interface BackupCopiesRow {
  /** The node's part of the bucket: `s3://<bucket>/<prefix>/<node id>/`. */
  where: string;
  /** How many finished ones are there. */
  kept: number;
  /** When the backup began that the last of them is of, null where there is none. */
  newest: string | null;
  /** When the backup on its way there began, null while none is. */
  copying: string | null;
  /** When the node first had a backup newer than any there, null where it has none. */
  since: string | null;
  /** Why the last try to copy it did not, the bucket's own answer in it, empty where
   *  none has failed. */
  failure: string;
  /** The node's word that one has waited too long. The Advisor's finding goes by it,
   *  and sends a person to this page. */
  overdue: boolean;
}

/** One live node that holds the company's data. */
export interface BackupNodeRow {
  node: string;
  /** Its status record counts. Where it does not, its schedule is unknown. */
  reported: boolean;
  /** Null where it runs none. */
  schedule: BackupScheduleRow | null;
}

/** One stream's reach in a backup. */
export interface BackupCover {
  stream: string;
  generation: number;
  seq: number;
}

/**
 * One node's newest backup — its manifest's claims — or the operator's newest
 * acknowledgement of one log, which covers that log alone.
 */
export interface BackupPointRow {
  owner: string;
  kind: BackupOwnerKind;
  /** When the copy STARTED: nothing in it is older. */
  taken_at: string;
  /** Where it was written, on the owner's host. */
  dir?: string;
  /** The taker checked the copy it wrote; an unverified point counts for no
   *  policy. */
  verified: boolean;
  /** The whole artefact. ABSENT on an acknowledgement, which asserts a copy the
   *  engine never saw — never zero. */
  bytes?: number;
  covers: BackupCover[];
  /** The trim may count it: the policy takes this owner's word and it was
   *  verified. */
  counted: boolean;
  /** Some log's backup term reads it: for at least one log it covers, it is
   *  the newest counted point. Several rows can carry it — under `operator`,
   *  one per log acknowledged. */
  newest: boolean;
}

/**
 * What a history row is of. `asked`: a backup somebody asked a node for, whom the
 * row names. `scheduled`: a node's own, which nobody asked for. `test`: a node's test
 * restore of its newest. Of a row of failures a schedule records the first.
 */
type BackupRunKind = "asked" | "scheduled" | "test";

/** One backup a node's schedule took or a person asked a node for, or one test
 *  restore. */
export interface BackupRunRow {
  id: string;
  at: string;
  /** The node whose disk holds the copy. */
  node?: string;
  kind: BackupRunKind;
  /**
   * Who asked, as every record names its author (`iam.ActorFor`): the seat a
   * person bound to one asks as (kind `human`), or the whole login of a
   * credential bound to none (kind `operator`). Empty on what nobody asked for.
   */
  actor: string;
  /** Which of the engine's author kinds `actor` is — `human` or `operator`. */
  actor_kind?: string;
  /**
   * The credential the request came through, where it names something the
   * actor does not — a person's machine token or browser session.
   */
  operator_id?: string;
  /** Where the backup went, or was to go; a test's is the backup it read back. */
  dir: string;
  outcome: BackupOutcome;
  /** A test restore that found no restore would take the backup. False on one that
   *  could not be run. */
  refused: boolean;
  summary: string;
}

export interface BackupsAnswer {
  policy: BackupPolicy;
  /** Newest first. */
  points: BackupPointRow[];
  /** By node id. */
  nodes: BackupNodeRow[];
  /** Newest first, over the event-retention window. */
  history: BackupRunRow[];
  /** The history filled its page, so older rows exist than those listed. */
  more: boolean;
  /** Which nodes the history was read from. */
  coverage: Coverage;
}
