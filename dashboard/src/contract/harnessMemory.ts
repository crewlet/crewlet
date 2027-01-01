/**
 * A seat's harness memory, as `seat_harness_memory` and `seat_harness_file`
 * send it: the files each harness the seat runs keeps in its home (a memory
 * index and its notes, the skills it wrote, its instruction files and its
 * configuration), which the engine carries from one launch to the next, and one
 * file's text a part at a time with the turn that wrote each part and what that
 * turn had read.
 *
 * EXACTLY WHAT `internal/api/queries` SENDS, held there by
 * `TestTheHarnessMemoryScreenReadsWhatTheAnswersSend` in both directions, the
 * three unions the engine's own closed sets. Every text in it is the harness's
 * or a model's words, redacted by the engine at the read: a screen shows it
 * as plain text, never as markup.
 */

/** What a file is to its harness, in the engine's four words
 *  (`executorkeep.FileKinds`): `config` is one its harness runs with or by, a
 *  subagent, a command or a hook's script. */
export type HarnessFileKind = "memory" | "skill" | "instructions" | "config";

/** Who wrote what a turn read, in the engine's four words (`iam.ActorKinds`). */
export type HarnessAuthorKind = "agent" | "human" | "operator" | "system";

/** One author of what a turn was served: a seat where it holds one. */
interface HarnessAuthor {
  kind: HarnessAuthorKind;
  seat?: string;
}

/** What the turn that wrote an entry had read. */
export interface HarnessTurnRead {
  /** At most eight authors named; the rest are counted in `more_authors`. */
  authors: HarnessAuthor[];
  more_authors: number;
  /** The count stopped at `more_authors`: more than that many. */
  more_authors_past: boolean;
  /** Something it read came from outside the company. */
  outside: boolean;
  /** It read web content nothing attributes. */
  web: boolean;
}

/** One entry of a file as the listing shows it: its key in the file's format
 *  ("" for a file kept whole) and the turn that wrote it, absent where a
 *  record's actor wrote it rather than a turn. */
interface HarnessMemoryEntry {
  key: string;
  turn_id?: string;
  read: HarnessTurnRead | null;
}

/** What a harness file's row says of it, no contents. */
interface HarnessFileRow {
  /** Its path in its harness's home (`memory/MEMORY.md`). */
  path: string;
  kind: HarnessFileKind;
  /** The format its entries are split by (`whole_file`). */
  format: string;
  size: number;
  /** A store of its harness's, a SQLite file kept whole and never shown as
   *  text. */
  binary: boolean;
  /** The actor of the record that last wrote it, and when. */
  written_by: string;
  written_at: string;
}

/** One harness file as a listing shows it: its row and its entries. */
export interface HarnessMemoryFile extends HarnessFileRow {
  /** The skill directory the file belongs to (`skills/deploy`), absent for a
   *  file of none: a skill is one entry, deleted by its directory alone. */
  skill?: string;
  /** The files a delete of `skill` takes its record out of (Hermes Agent's
   *  curation record), unless another kept skill carries its name; absent for
   *  a skill its harness does not load, such as an archived one. */
  skill_records?: string[];
  entries: HarnessMemoryEntry[];
}

/** Why a take left a file out, in the engine's words
 *  (`executorkeep.LeftOutReasons`). A newer build's reason is sent as it came,
 *  so a file's `why` is read as text. */
export type HarnessLeftOutWhy =
  | "too_large"
  | "not_text"
  | "bad_path"
  | "over_set"
  | "no_room"
  | "delivered"
  | "unbased"
  | "unapplied"
  | "pending"
  | "still_running"
  | "unkeyed"
  | "other_key"
  | "in_checkout"
  | "never_carried"
  | "holds_secret"
  | "overrules_launch"
  | "invalid"
  | "same_name"
  | "setup_unknown"
  | "unlisted"
  | "evicted"
  | "outside_home"
  | "holds_harness_files"
  | "place_unchecked"
  | "place_unusable"
  | "held_by_seat"
  | "place_untimed"
  | "store_refused"
  | "not_restored"
  | "changed_meanwhile"
  | "removal_held"
  | "state_file"
  | "rebuilt"
  | "untaken"
  | "unanswered"
  | "unmerged_evicted"
  | "changed_unkept";

/** One file a set's takes left out, or one entry of it (`entry`, by its name,
 *  such as a setting's), by why, however many of them did: `size` is
 *  a store's bytes, those of any file `changed_meanwhile`, of a text
 *  `changed_unkept` or `unmerged_evicted`, or the disk space of an `other_key`
 *  directory, null for one nobody sized or the run emptied. With
 *  no `path` it is the files no take could name, `files` of them as the last
 *  such take counted. */
export interface HarnessMemoryLeftOut {
  path: string;
  entry?: string;
  why: string;
  size: number | null;
  files: number;
  /** How many of the set's listed takes left it out. */
  takes: number;
  /** The last such take's turn, and when the log recorded that take, which may
   *  be long after its run. */
  turn_id: string;
  at: string;
  /** The set's newest take left it out: every other line is past. */
  newest: boolean;
}

/** One harness's files of a seat, in path order, and what its takes left out,
 *  the newest first: empty where none left anything out, null where the data
 *  node that answered runs a build that does not say. */
export interface HarnessMemorySet {
  harness: string;
  files: HarnessMemoryFile[];
  left_outs: HarnessMemoryLeftOut[] | null;
  /** Each text a run left that another change stands in the place of, kept
   *  until it is merged: null as `left_outs` is. */
  unmerged: HarnessMemoryUnmerged[] | null;
}

/** One text of a file no run has merged yet, named by its digest: the turn that
 *  wrote it, what that turn had read, and when the log recorded it. */
export interface HarnessMemoryUnmerged {
  path: string;
  kind: HarnessFileKind;
  digest: string;
  size: number;
  turn_id: string;
  read: HarnessTurnRead | null;
  at: string;
}

/** What waits of a seat's harness memory for a node that can apply it. */
export interface HarnessMemoryWaiting {
  runs: number;
  /** When the oldest was taken, null for none. */
  since: string | null;
  /** How many more waiting records cannot be read, so are never applied. */
  unread: number;
}

/** A page of a seat's harness memory, a harness at a time in name order. */
export interface HarnessMemoryAnswer {
  handle: string;
  harnesses: HarnessMemorySet[];
  /** Where a vendor keeps the memory of a harness of the seat's chain, which no set lists, in the
   *  engine's words: one sentence each, empty for none. */
  vendor_kept: string[];
  /** What waits to be applied, so is in no set yet; null where the store it
   *  waits in did not say. */
  waiting: HarnessMemoryWaiting | null;
  next_cursor?: string;
  read_level: string;
}

/** One part of a file's text, redacted: an entry's key, the turn that wrote it
 *  and what that turn had read (null where no entry carries the key). */
export interface HarnessFilePart {
  key: string;
  text: string;
  turn_id?: string;
  read: HarnessTurnRead | null;
}

/** One harness file's text, as its format splits it. */
export interface HarnessFileAnswer {
  handle: string;
  harness: string;
  /** In file order, each with its entry's turn and read; empty where
   *  `unreadable` says why nothing was read. A store (`file.binary`) is one
   *  part of no text. */
  parts: HarnessFilePart[];
  /** How many parts past the read's bound were left out whole. */
  parts_omitted: number;
  /** Why the file is shown whole rather than by entry, where the format did
   *  not split it. */
  whole?: string;
  /** Why the file's content could not be read. */
  unreadable?: string;
  /** The parts end before the file does, at the read's bound; the file's
   *  whole size is `file.size`. */
  cut: boolean;
  file: HarnessFileRow;
  /** The digest of the text no run has merged yet that `parts` is, absent for the
   *  file itself. */
  unmerged?: string;
  read_level: string;
}
