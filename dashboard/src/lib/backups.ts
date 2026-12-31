/**
 * Taking a backup from the dashboard, and the words the Backups section draws
 * the fleet's record in.
 *
 * # What a backup from here is
 *
 * `POST /backup` on the node serving this page, which copies that node's whole
 * durable state — both databases and every stream, the company's sealed
 * credentials included — into a directory ON THAT NODE'S HOST: the one `?dir=`
 * names, or, with none, beside the node's own scheduled backups, which removes it
 * as newer ones come. Nothing is downloaded; `crewlet backup` is a client of the
 * same route. The engine audits it (`backup_requested`), so the history below the
 * button holds this one too.
 *
 * Pure values over the wire types, so the rules are tested without a screen.
 */

import type {
  BackupCover,
  BackupNodeRow,
  BackupOwed,
  BackupOwnerKind,
  BackupPointRow,
  BackupPolicy,
  BackupRunRow,
  BackupScheduleRow,
} from "~/contract/backups.ts";
import { RestError } from "~/protocol/rest.ts";
import { ago } from "./ago.ts";
import { fmtBytes, fmtDateTime, sentence } from "./format.ts";
import { authorityWords, refusalText } from "./refusal.ts";

/**
 * How long the dashboard waits for a copy, in milliseconds.
 *
 * TWELVE HOURS, the `crewlet backup` CLI's own wait and for its reason: the
 * route is synchronous and a copy is bounded by the size of the store, the
 * stream estate and — on `s3` — the company's files, and a FIRST copy of a
 * large company's files is hours over a modest link. The cost of too short a
 * wait is the confusing one, a screen calling a backup failed while the engine
 * finishes writing a perfectly good one. A ceiling, not an expectation.
 */
export const BACKUP_WAIT_MS = 12 * 60 * 60_000;

/** Who wrote a point, as the owner column says it. */
export const OWNER_KIND_WORDS: Record<BackupOwnerKind, string> = {
  node: "Node copy",
  operator: "Operator acknowledgement",
};

/**
 * What a row of the history came to: the word its outcome says, and the sentence
 * behind it. A test names itself, so a list holding both kinds reads as one, and a
 * test nobody could run is no word against its backup.
 */
export function runOutcome(run: BackupRunRow): {
  label: string;
  title: string;
  tone: "positive" | "critical" | "caution";
} {
  const at = fmtDateTime(run.at);
  if (run.kind !== "test") {
    return run.outcome === "applied"
      ? { label: "Written", title: `Manifest written ${at}`, tone: "positive" }
      : { label: "Failed", title: "Incomplete, not a usable backup", tone: "critical" };
  }
  if (run.outcome === "applied") {
    return { label: "Test passed", title: `Read back and opened ${at}`, tone: "positive" };
  }
  return run.refused
    ? { label: "Test failed", title: "No restore would take this backup", tone: "critical" }
    : { label: "Test not run", title: "This says nothing about the backup", tone: "caution" };
}

/** The value of `take` that opens the Take a backup dialog on arrival: what a
 *  notice that a backup is missing links to (`lib/attention.ts`), and the
 *  backup alarm's own gesture. */
export const TAKE_BACKUP = "backup";

/** Which backups a log's trim counts, as Backups' policy row says it. */
export const POLICY_LABELS: Record<BackupPolicy, string> = {
  engine: "Any node's verified copy",
  operator: "Copies an operator confirmed",
};

/** Where a schedule that owes a backup stands, in a word or few. */
const OWED_WORDS: Record<Exclude<BackupOwed, "">, string> = {
  busy: "Waiting for another backup",
  behind: "Catching up first",
  stopping: "Stopping",
  no_room: "No room",
  failed: "Failed",
};

/**
 * Where a node's own backups stand: the words its row says, and whether they
 * call for somebody. What passes by itself (another backup, a node catching up or
 * stopping) is no warning, and neither is a schedule a person switched off.
 */
export function backupStanding(row: BackupNodeRow): { label: string; warns: boolean } {
  if (!row.reported) return { label: "Not reported yet", warns: false };
  const schedule = row.schedule;
  if (!schedule) return { label: "Off", warns: false };
  if (schedule.taking) return { label: "Backing up now", warns: false };
  if (schedule.owed) {
    return {
      label: OWED_WORDS[schedule.owed] ?? schedule.owed,
      warns: schedule.owed === "no_room" || schedule.owed === "failed",
    };
  }
  return { label: schedule.kept === 0 ? "Waiting for its first" : "Up to date", warns: false };
}

/**
 * Why a schedule took none and what to do about it, for a state that does not pass
 * by itself. Undefined for every other, and while one is being taken, which may be
 * the end of it.
 */
export function backupTrouble(schedule: BackupScheduleRow, now: number): string | undefined {
  if (schedule.taking) return undefined;
  const due = `Due ${ago(schedule.since, now, { clock: true })} and not taken`;
  switch (schedule.owed) {
    case "no_room":
      return `${due}: ${noRoom(schedule)}`;
    case "failed":
      return `${due}: the copy failed. The backup history says why.`;
    default:
      return undefined;
  }
}

/** What a disk without the room wanted, and what to do about it. */
function noRoom({ needs, free }: { needs: number; free: number }): string {
  const short =
    needs > 0
      ? `it needs ${fmtBytes(needs)} and the disk has ${fmtBytes(free)} free`
      : `the disk filled up as it was copied, with ${fmtBytes(free)} free now`;
  return `${short}. Free some, or name a larger disk as \`backup.dir\` in the node configuration file.`;
}

/** Why a test restore that is due waits for something that passes by itself. */
const HELD_UP_WORDS: Partial<Record<BackupOwed, string>> = {
  busy: "a backup keeps running there",
  behind: "the node is still catching up with the company's logs",
  stopping: "the node is on its way down",
};

/**
 * What is wrong with a node's test restores, and what to do about it: the word its
 * row says, and the sentence under it. Undefined where the last one passed, or one
 * waits for what passes by itself.
 *
 * WHAT NEEDS SOMEBODY LEADS. One backup that failed is replaced and tested with
 * nobody's help, so that is said only where nothing keeps it from happening. What the
 * node calls unproven is always said, since the Advisor sends a person to this page
 * for it.
 */
export function testTrouble(
  schedule: BackupScheduleRow,
  now: number,
): { label: string; says: string } | undefined {
  const test = schedule.test;
  if (test.in_a_row > 1) {
    return {
      label: "Failed",
      says:
        `The last ${test.in_a_row} backups failed their test restore, so nothing shows that this ` +
        "node's would restore. The backup history says what was wrong. Check the disk they are on, " +
        "or name another as `backup.dir` in the node configuration file.",
    };
  }
  const due = `A test restore was due ${ago(test.since, now, { clock: true })} and has not passed`;
  if (test.owed === "no_room") return { label: "No room", says: `${due}: ${noRoom(test)}` };
  if (test.owed === "failed") {
    return { label: "Not run", says: `${due}: it could not be run. The backup history says why.` };
  }
  if (test.unproven) {
    const why = HELD_UP_WORDS[test.owed];
    return { label: "Overdue", says: why ? `${due}: ${why}.` : `${due}.` };
  }
  if (test.refused) {
    return {
      label: "Failed",
      says:
        `The backup it took ${ago(test.refused, now, { clock: true })} failed its test restore, so ` +
        "the fleet no longer counts it. Another is taken at once and tested as soon as it is there. " +
        "The backup history says what was wrong.",
    };
  }
  return undefined;
}

/**
 * What keeps a node's backups out of their bucket, and what to do about it: the word its
 * row says, and the sentence under it, with the bucket's own answer. Undefined where
 * every one is there, or one is on its way and may be the end of it.
 *
 * What the node calls overdue is always said, for [testTrouble]'s reason.
 */
export function copyTrouble(
  schedule: BackupScheduleRow,
  now: number,
): { label: string; says: string } | undefined {
  const copies = schedule.copies;
  if (!copies || (!copies.overdue && (!copies.failure || copies.copying))) return undefined;
  const due =
    `A copy to \`${copies.where}\` was due ${ago(copies.since, now, { clock: true })} ` +
    "and has not arrived";
  if (copies.failure) {
    return {
      label: "Failed",
      says:
        `${due}. The last try said: “${copies.failure}”. Check the bucket, and \`backup.offsite\` in ` +
        "the node configuration file.",
    };
  }
  return {
    label: "Overdue",
    says: copies.copying ? `${due}: it is still being sent.` : `${due}.`,
  };
}

/**
 * The oldest of the points some log's trim reads, and how many there are — or
 * undefined while no log's trim reads any.
 *
 * THE OLDEST, because each log is trimmed against the newest counted backup that
 * covers it: under `operator` there is one such point per log acknowledged, and
 * the one that matters is the stalest — the log the backup-age alarm names
 * first. Picking the freshest hid a log days past its acknowledgement behind
 * another acknowledged a minute ago.
 */
export function oldestRead(
  points: BackupPointRow[],
): { point: BackupPointRow; of: number } | undefined {
  const read = points.filter((p) => p.newest);
  if (read.length === 0) return undefined;
  // BY INSTANT, never by the string: the engine writes fractional seconds only
  // where there are some, and "…:00.5Z" sorts before "…:00Z" as text.
  const point = read.reduce((a, p) => (Date.parse(p.taken_at) < Date.parse(a.taken_at) ? p : a));
  return { point, of: read.length };
}

/** One stream's reach, as a line: `CREWLET_TRACKER_LOG @900 (generation 2)`. */
export function coverWords(cover: BackupCover): string {
  return `${cover.stream} @${cover.seq} (generation ${cover.generation})`;
}

/**
 * Whether a directory can be asked for at all: absolute, on the engine host's
 * POSIX rules — the engine ships for linux and darwin only, and a relative path
 * would be resolved against a working directory nobody at this browser can
 * see. The engine refuses one too; this says so before the round trip.
 */
export function isAbsoluteDir(dir: string): boolean {
  return dir.trim().startsWith("/");
}

/**
 * A directory to offer on a node that runs no schedule, beside the newest copy
 * THIS node wrote: its parent,
 * with a fresh UTC stamp as the leaf — so the second backup lands next to the
 * first. Empty when this node has never backed up, because inventing a
 * location on somebody's host would be choosing where their credentials go —
 * and empty too when that copy sat directly under `/`, for the same reason: a
 * new directory at the filesystem root is not "beside" anything an operator
 * chose.
 *
 * THE ENGINE REFUSES A DIRECTORY THAT IS NOT EMPTY, so the offer must never be
 * one a backup already went to. The stamp is to the SECOND, and a leaf that
 * still names a directory this node was asked for (`used` — its register
 * point and every history row, a failed request's debris included) takes a
 * `-2`, `-3` … suffix: stamped to the minute, reopening the dialog in the
 * minute of the last copy offered that copy's own directory.
 */
export function suggestDir(
  points: readonly BackupPointRow[],
  node: string | undefined,
  now: Date,
  used: Iterable<string> = [],
): string {
  const mine = points.find((p) => p.kind === "node" && p.owner === node && p.dir);
  const dir = trimSlashes(mine?.dir ?? "");
  const cut = dir.lastIndexOf("/");
  if (cut <= 0) return "";
  const parent = dir.slice(0, cut);
  const taken = new Set<string>([dir]);
  for (const d of used) taken.add(trimSlashes(d));
  const base = `${parent}/crewlet-${stamp(now)}`;
  let offer = base;
  for (let n = 2; taken.has(offer); n++) offer = `${base}-${n}`;
  return offer;
}

function trimSlashes(dir: string): string {
  return dir.replace(/\/+$/, "");
}

/** `20260930-120405`: sortable, and legal in every filesystem the engine runs on. */
function stamp(now: Date): string {
  const two = (n: number) => String(n).padStart(2, "0");
  return (
    `${now.getUTCFullYear()}${two(now.getUTCMonth() + 1)}${two(now.getUTCDate())}` +
    `-${two(now.getUTCHours())}${two(now.getUTCMinutes())}${two(now.getUTCSeconds())}`
  );
}

/**
 * What `POST /backup` answers when it wrote a backup — the fields this page
 * reports. A shape of the dashboard's own rather than the engine's manifest,
 * for the reason the CLI decodes into its own: a newer node's manifest must not
 * fail an older page over a field it does not print.
 */
export interface TakenBackup {
  /** Where it went: the directory asked for, or the one the node chose. */
  dir: string;
  taken_at: string;
  finished_at: string;
  node_id: string;
  stores?: { bytes: number }[];
  streams?: { bytes: number }[];
}

/** The whole artefact's size: every database copy and every stream snapshot. */
export function takenBytes(manifest: TakenBackup): number {
  const sum = (rows: { bytes: number }[] | undefined) =>
    (rows ?? []).reduce((total, row) => total + (row.bytes ?? 0), 0);
  return sum(manifest.stores) + sum(manifest.streams);
}

/**
 * The refusals `POST /backup` makes over the fleet's own state, each with the
 * sentence said when an engine sends no hint — its hint, as a sentence of its
 * own, is said when it does.
 */
const FLEET_REFUSALS = new Map<string, string>([
  ["objects_unreachable", "The object store did not answer for the company's files."],
  [
    "objects_moved",
    "The company's files began to move to another object store while the backup was taken; take the backup again.",
  ],
  [
    "record_unreadable",
    "A log this backup replays holds a record a newer build wrote; take the backup from a node running that build.",
  ],
  [
    "record_unverified",
    "A log this backup replays holds a record signed under a key this node does not hold; take the backup from a node that holds it.",
  ],
  [
    "log_recreated",
    "This node's copy is keyed to a log that has since been recreated; take the backup once the node has re-keyed to it, or from a node that has.",
  ],
  [
    "log_gap",
    "A log a restore would replay no longer holds every record the copy needs; take the backup again.",
  ],
  [
    "log_gap_unknown",
    "Nothing says whether the usage log lost records the copy needs or only holds newer ones; take the backup again.",
  ],
]);

/**
 * Why a backup was not taken, whether it is the directory's fault, and
 * whether nobody can say it was not taken (`unsure`: no answer, or one the
 * engine did not write, while the copy may still finish).
 *
 * THE ENGINE NAMES ONLY THE CALLER'S OWN MISTAKE (a 400 carries the detail —
 * a relative path, a directory that is not empty) and keeps every other reason
 * in its log, so this says where to look rather than inventing one.
 */
export function backupRefusal(err: unknown): {
  field: boolean;
  message: string;
  unsure?: boolean;
} {
  if (!(err instanceof RestError)) {
    return { field: false, message: err instanceof Error ? err.message : String(err) };
  }
  if (err.unauthorized) {
    // THE ACCESS THE REFUSAL NAMED — Admin — or, for nobody signed in, that
    // somebody has to be.
    return { field: false, message: authorityWords("Taking a backup", err) };
  }
  if (err.status === 0) {
    return {
      field: false,
      message: "No answer in time. The copy may still finish; check the history.",
      unsure: true,
    };
  }
  // AN ANSWER THE ENGINE DID NOT WRITE ([RestError.unanswered]) says nothing
  // of the copy, which may still be running: no directory is at fault, and no
  // engine log holds its reason.
  if (err.unanswered) {
    return {
      field: false,
      message: `${refusalText(err)} The copy may still finish; check the history.`,
      unsure: true,
    };
  }
  if (err.status === 400) {
    return {
      field: true,
      message: err.detail || err.sentence || "The engine refused this directory.",
    };
  }
  // ANOTHER BACKUP IS RUNNING on this node: nothing failed and nothing was
  // written, so the copy-failed sentence below would send the reader to a log
  // with nothing wrong in it.
  if (err.code === "backup_running") {
    return {
      field: false,
      message:
        "A backup is already running on this node, and two at once would share its one trim hold. Nothing was written; take this one once it finishes. The history on this page records it.",
    };
  }
  // A DISK HAS NO ROOM FOR IT, and nothing of it is kept, so the sentence below
  // about what was written there would be wrong. The engine's hint says how much
  // the backup needs, how much is free and what to do.
  if (err.code === "backup_no_room") {
    return {
      field: false,
      message: err.hint
        ? sentence(err.hint)
        : "A disk has no room for this backup. Nothing of it was kept.",
    };
  }
  // THE FLEET'S STATE RATHER THAN THIS NODE'S: the object store did not
  // answer, a log the backup replays holds a newer build's record or one signed
  // under a key this node does not hold, the copy is keyed to a log since
  // recreated, or a log is missing records the copy needs.
  // The engine says what to do in its hint; the copy-failed sentence below
  // would send the reader to a node with nothing wrong on it. The hint is a
  // CLAUSE — lower-case and unstopped — so it is made a sentence before the
  // one that follows it, or the two run together.
  const fleet = FLEET_REFUSALS.get(err.code);
  if (fleet !== undefined) {
    return {
      field: false,
      message: `${err.hint ? sentence(err.hint) : fleet} Whatever was written there has no manifest, so it is not a backup.`,
    };
  }
  return {
    field: false,
    message: "The copy failed. The engine log has the reason (api_backup_failed).",
  };
}
