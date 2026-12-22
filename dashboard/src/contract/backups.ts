/**
 * `backups`: what this fleet has backed up — each node's newest point and the
 * operator's newest acknowledgement of each log, as the fleet's register holds
 * them and marked by the policy the trim takes; where each node's own schedule
 * stands, from its status record; and every backup a schedule or a person had a
 * node take, from the event log each node keeps, failures included.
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
 * What a backup came to. `applied`: its manifest was written. `failed`: it was
 * not, and there is no backup.
 */
export type BackupOutcome = "applied" | "failed";

/**
 * Whose word the trim takes for what is backed up
 * (`stream.tracker_retention.backup_floor`): every data node's verified copy
 * (`engine`), or the operator's acknowledgement alone (`operator`).
 */
export type BackupPolicy = "engine" | "operator";

/**
 * Why the backup a node's schedule owes was not taken, empty where it owes none.
 * `busy`: somebody's own is running there. `behind`: the node is catching up with
 * the company's logs. `stopping`: it is on its way down. `no_room`: its disk has
 * no room for one, older ones counted. `failed`: the last one ended in an error.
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
 * Whose backup a history row is. `asked`: one somebody asked a node for, whom
 * the row names. `scheduled`: a node's own, which nobody asked for; of a row of
 * failures a schedule records the first.
 */
export type BackupRunKind = "asked" | "scheduled";

/** One backup a node's schedule took, or a person asked a node for. */
export interface BackupRunRow {
  id: string;
  at: string;
  /** The node whose disk holds the copy. */
  node?: string;
  kind: BackupRunKind;
  /**
   * Who asked, as every record names its author (`iam.ActorFor`): the seat a
   * person bound to one asks as (kind `human`), or the whole login of a
   * credential bound to none (kind `operator`). Empty on a `scheduled` one.
   */
  actor: string;
  /** Which of the engine's author kinds `actor` is — `human` or `operator`. */
  actor_kind?: string;
  /**
   * The credential the request came through, where it names something the
   * actor does not — a person's machine token or browser session.
   */
  operator_id?: string;
  dir: string;
  outcome: BackupOutcome;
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
  /** The history filled its page, so older backups exist than those listed. */
  more: boolean;
  /** Which nodes the history was read from. */
  coverage: Coverage;
}
