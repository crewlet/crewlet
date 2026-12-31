/**
 * A seat's executor sessions, as `executor_sessions` and `executor_session`
 * send them: every turn whose executor captured its harness's session, or that
 * read its conversation as its first launch began — how the turn ended, what it
 * was asked, whether its session is still kept, and which launch would
 * continue it — and one session's transcript, a page at a time.
 *
 * EXACTLY WHAT `internal/api/queries` SENDS, held there by
 * `TestTheSessionsScreenReadsWhatTheAnswersSend` in both directions: every
 * member declared here is a key an answer carries, every key an answer carries
 * is declared, the six unions are the engine's own closed sets — so a screen
 * keyed by them (`routes/agents/seat/Sessions.tsx`) has a word for every value
 * the engine sends — a schedule's key is known by the engine's own prefix, and
 * a session in progress kept since it was read is said in the engine's words.
 *
 * Every text a harness, a model or a person wrote — an entry's text, the ask's
 * excerpt, an ending's prose — reaches the client REDACTED: the engine runs its
 * one redaction pass over each at the read, whatever the capture did.
 */

import type { LogPosition } from "./positions.ts";

/**
 * What a schedule's conversation key starts with (`notify.SchedulePrefix`): a
 * schedule is a conversation of each seat that runs it, keyed this, then the
 * schedule's scope, the scope's id and its name, each escaped as a URL path
 * segment (`notify.ScheduleConversation`) — which a row prints decoded.
 */
export const SCHEDULE_CONVERSATION_PREFIX = "schedule/";

/**
 * What a follow-up's own conversation key starts with (`notify.FollowUpPrefix`):
 * the conversation a follow-up's fires continue where the turn that scheduled
 * it was on none, keyed this, then the seat's handle and the follow-up's id,
 * each escaped as a schedule's parts are (`notify.FollowUpConversation`).
 */
export const FOLLOWUP_CONVERSATION_PREFIX = "followup/";

/**
 * What the engine tells a reader of a turn that has not ended whose row names a
 * newer capture than the one they read (`executorread.LiveKept`): that it has
 * not ended, and its runs have kept its session — "again since", where its
 * refusal of a later page's cursor says it of a session a page was read from.
 * The screen's banners say it in the same words, of the transcript on screen.
 */
export const LIVE_KEPT = "has not ended, and its runs have kept its session";

/** How a turn ended, in the engine's four words (`executorkeep.Outcomes`). */
export type SessionOutcome = "completed" | "failed" | "stopped" | "lost";

/**
 * Where a launch would continue a turn's session (`sandbox.ContinuesIns`): in
 * whichever box the launch gets — a relaunch from the turn's kept capture (in
 * the box its job parked in, where that capture was taken while the job still
 * worked, from the copy that box holds, which went on past it), or the
 * conversation's next turn from its head; or, a relaunch's alone, only in the
 * box the turn's run parked in, while that box is held.
 */
export type SessionContinuesIn = "any_box" | "parked_box";

/**
 * Which launch would continue a turn's session (`sandbox.ContinuedBys`): a
 * relaunch of the turn, while it is live; or its conversation's next turn, once
 * it has ended — or is ending, its end not yet on the log — which continues only
 * the conversation's head, the newest session in its line; or, for a turn of a
 * schedule's conversation, the schedule's next fire, the same launch told in
 * the schedule's words — a schedule is a conversation of each seat that runs
 * it, every fire a turn of it.
 */
export type SessionContinuedBy = "relaunch" | "next_turn" | "next_fire";

/**
 * A capture of a turn's session no row names (`executorkeep.Unkept`): its
 * place among the turn's captures, and why it was not kept — the engine's
 * words, which quote what refused it, redacted.
 */
interface SessionUnkept {
  launch_seq: number;
  capture_seq: number;
  /** Why, in the one vocabulary (`SessionLoss`). */
  loss: SessionLoss;
  reason: string;
}

/**
 * A session a launch of a turn spent (`executorkeep.SpentSession`): out of its
 * model's context (`context_exhausted`), refused by its provider
 * (`request_refused`), its resume refused by its harness (`resume_refused`),
 * or one no run could start in (`resume_unstarted`). Retired: no launch
 * continues it.
 */
interface SessionSpent {
  session: string;
  loss: SessionLoss;
}

/**
 * Why a run did not continue the newest session its turn or conversation left
 * (`executorkeep.Losses`): a fault, or one of the deliberate losses
 * (`context_exhausted`, `request_refused`, `resume_refused`, `resume_unstarted`,
 * `roots_withheld`, `history_too_large`, `harness_changed`,
 * `budget_floor`, `entry_changed`, `node_memory`).
 * A newer engine may send one this build does not name, said as
 * `SESSION_UNNAMED_LOSS`.
 */
export type SessionLoss =
  | "too_large"
  | "keep_failed"
  | "no_spool_room"
  | "store_refused"
  | "log_refused"
  | "capture_late"
  | "release_floor"
  | "box_refused"
  | "restore_failed"
  | "box_lost"
  | "unstated"
  | "context_exhausted"
  | "request_refused"
  | "resume_refused"
  | "resume_unstarted"
  | "roots_withheld"
  | "history_too_large"
  | "harness_changed"
  | "budget_floor"
  | "entry_changed"
  | "node_memory";

/** What the run did instead (`executorkeep.Insteads`): a fresh session, or an
 *  older one, which ends before the work the lost one held. */
export type SessionInstead = "fresh" | "older";

/**
 * Each loss as a clause of the engine's sentence (`executorkeep.Loss.Words`),
 * held to the engine's by `TestTheSessionsScreenReadsWhatTheAnswersSend`.
 */
export const SESSION_LOSS_WORDS: Record<SessionLoss, string> = {
  too_large: "its session was larger than one is kept at: 94 MiB in all, at most 48 MiB of it text",
  keep_failed: "its session could not be taken out of its box and kept",
  no_spool_room: "the node had no spool room to keep its session",
  store_refused: "the object store refused its session",
  log_refused: "the executor log did not record its session",
  capture_late: "its newest session was still being kept when the run started",
  release_floor: "its session was written by a harness release or format no box continues",
  box_refused: "the box's harness would not continue its session",
  restore_failed: "its session could not be restored into the box",
  box_lost: "its box was lost before its session was kept",
  unstated: "nothing recorded why its session was not kept",
  context_exhausted: "its session ran out of its model's context",
  request_refused: "its model's provider refused the request its session makes",
  resume_refused: "its harness refused to resume its session",
  resume_unstarted: "no run could start in its session",
  roots_withheld: "resuming its session could load a repository's config this start does not",
  history_too_large: "its session's history is larger than its harness loads on a resume",
  harness_changed:
    "the seat now runs another harness, which cannot continue a session this one wrote",
  budget_floor: "the seat's budget windows cannot carry what its session sends again",
  entry_changed: "the launch runs under another providers.llm entry than its session ran under",
  node_memory: "resuming it would take more of the node's memory than the node keeps for its runs",
};

/** How a loss this build does not name is said (`executorkeep.UnnamedLossWords`). */
export const SESSION_UNNAMED_LOSS = "for a reason this build does not name";

/**
 * A run's verdict on a session it did not continue (`executorkeep.NotContinued`):
 * the loss, what it did instead, the turn whose session was lost where it is
 * not the run's own, and the older turn or older capture of its own turn it
 * continued instead. `detail` is the engine's account, quoting what refused,
 * redacted.
 */
export interface SessionNotContinued {
  loss: SessionLoss;
  instead: SessionInstead;
  lost_turn?: string;
  older_turn?: string;
  older?: { launch_seq: number; capture_seq: number };
  detail?: string;
}

/**
 * The engine's account of how a turn ended (`executorkeep.Ending`): what a
 * harness's transcript cannot know. Every member but the outcome is sent only
 * where the way the turn ended establishes it.
 */
interface SessionEnding {
  outcome: SessionOutcome;
  /** The turn's decision: its reviewer's last, or what it ended itself on
   *  without one (`skipped`, `handed_over`). */
  decision?: string;
  /** The turn id of the seat's run the turn gave what it was asked to, which
   *  owed the answer from there: sent beside the decision `handed_over`. */
  handed_to?: string;
  /** The turn's reply reached the party waiting on it. */
  delivered?: boolean;
  /** The surface the party waiting on the turn waits on: where its reply was
   *  owed, whether or not it went. */
  delivered_to?: string;
  /** Every further surface the reply was owed on, beside `delivered_to`, each
   *  a party waiting on the turn; `delivered` says whether every one got it. */
  delivered_also?: string[];
  /** Whether the reply went is not known: the turn's record of its calls was
   *  cut to stay bounded, and the calls it kept show no delivery. Never sent
   *  beside `delivered`. */
  delivery_unknown?: boolean;
  /** The reviewer's account of what landed — a model's words. */
  completed_work?: string;
  /** The executor's own evidence of what stopped a blocked round. */
  blocked_on?: string;
  /** Who stopped the turn, and the reason they gave in their own words. */
  stopped_by?: string;
  stop_reason?: string;
  /** The engine's account of the guard, the budget or the loss that ended it. */
  failure?: string;
  /** The turn's newest capture of its session, where it is newer than the
   *  one its row names: the row then names an older one its turn went on
   *  past (`went_on`), or none of the turn's. */
  unkept?: SessionUnkept;
  /** The turn went on past the session its row names: its last word was not
   *  kept, so that session, where the row names one, was kept while the turn
   *  still worked and holds what the turn did up to there, not after. Not
   *  sent where the row holds the `last_word` its end named. */
  went_on?: boolean;
  /** The turn's last word — the final capture of its last launch that ran a
   *  job — where its end said it went on and that capture was its newest. Sent
   *  without `went_on` where the row holds it after all, its record taken by
   *  the log although the run's own record held it refused. */
  last_word?: { launch_seq: number; capture_seq: number };
  /** The sessions a launch of the turn spent, each with how. No launch
   *  continues any of them. */
  spent_sessions?: SessionSpent[];
  /** What the turn's runs did not continue: the first verdict and the newest. */
  not_continued?: SessionNotContinued[];
}

/** One turn's executor session. */
export interface ExecutorSessionRow {
  turn_id: string;
  /** The surface-scoped conversation the turn served, "" for none. */
  conversation_key: string;
  work_key: string;
  /** The harness that wrote the session, and its release as the box printed it. */
  harness: string;
  harness_version: string;
  /** When the turn's newest capture was recorded; null where nothing was. */
  captured_at: string | null;
  /** When the turn's end was recorded; null while the turn runs. */
  ended_at: string | null;
  ending: SessionEnding | null;
  /** The opening of what the turn was asked. */
  ask_excerpt: string;
  /** The row still names a session's object, of `object_bytes` sealed, and
   *  the media it keeps apart, of `media_bytes` sealed (each media object
   *  counted on every row naming it). */
  kept: boolean;
  object_bytes: number;
  media_bytes: number;
  /**
   * The row keeps the newest compaction summary its harness wrote of the
   * session, apart from it, `summary_bytes` long as kept: what a transcript of
   * a row that keeps no session reads as (`summary`).
   */
  summary_kept: boolean;
  summary_bytes: number;
  /**
   * The row names the session of a turn that has not ended: the newest its
   * runs have kept, which its run may have gone on past
   * (`executordomain.Session.InProgress`).
   */
  in_progress: boolean;
  /**
   * What the engine tells every reader of a session in progress, in its own
   * sentence (`executordomain.Session.InProgressNote`): that the turn has not
   * ended, that this is the newest session its runs have kept and when it was
   * captured, that its run may have gone on past it, and that its last call may
   * have no result yet. The engine's words alone. Absent on any other row.
   */
  in_progress_note?: string;
  /**
   * What the engine tells every reader of an ended turn's row kept up to a
   * session it went on past, or of a turn that was lost, in its own sentence
   * (`executordomain.Session.WentOnNote`): that, and which newer capture was
   * not kept and why where its end names one — that reason redacted. Absent on
   * any other row.
   */
  kept_note?: string;
  /** What the turn's runs did not continue, in the engine's sentence of each
   *  (`executordomain.Session.NotContinuedNote`), drawn as sent. */
  not_continued_note?: string;
  /** That the kept session was trimmed past the bound to what its harness's
   *  resume loads, so its transcript begins at its newest compaction, in the
   *  engine's sentence (`executordomain.Session.TrimmedNote`), drawn as sent.
   *  Absent on any other row. */
  trimmed_note?: string;
  /** The plan files the kept session's pack left out to keep it within the
   *  bound, largest first, each with its size, in the engine's sentence
   *  (`executordomain.Session.ShedNote`), drawn as sent. Absent on any other
   *  row. */
  shed_note?: string;
  /**
   * The ended turn whose session this turn's first launch was handed to
   * continue: its conversation's head as the turn's dispatch read it, the one
   * of its ended turns with a kept session that read it last. Absent where the
   * read named none, or the log held none for it. Whether a launch took it up
   * is the turn's executor records' to say.
   */
  base_turn?: string;
  /** What the turn held of its agent's emails, absent for none. A reader who may
   *  not read those is sent the row without what the turn was asked and said. */
  emails?: string;
  /**
   * Which launch `continuable` is about: `next_fire` for an ended turn of a
   * schedule's conversation, `next_turn` for any other's. Absent where no
   * launch would ever continue the session — a turn that served no
   * conversation — and on a transcript's later page.
   */
  continued_by?: SessionContinuedBy;
  /**
   * Whether that launch would continue this session, as far as the engine can
   * know before a box is chosen: decided as the launch decides it, for the
   * member the node holding the seat would launch it on now — a relaunch of a
   * live turn on the turn's own revision; an ended turn's conversation's next
   * turn (a schedule's next fire), which continues only the conversation's
   * head, the newest session in its line, on the revision live when it comes.
   * Whether the box a launch gets takes the session up, and whether the seat's
   * budget can carry it, are the launch's to find out. Null where it cannot be
   * decided now — a run record or a log row that could not be read, a job still
   * working or being collected, a capture still being kept or whose record
   * awaits the log's answer, what the launch is launched on not to be said
   * (every member of the seat's chain sitting out its plan, no node holding
   * the seat, the node holding it not answering), a relaunch only the resume
   * of its job's collection decides, a turn whose end is not on the log yet —
   * which `not_continuable` then says: an unknown is
   * never sent as a no. A transcript's later page leaves it null, its first
   * page having said it.
   */
  continuable: boolean | null;
  /** Where the launch would continue it; present only where it would. */
  continues_in?: SessionContinuesIn;
  /** Why the launch would not continue it, why that cannot be said now, or —
   *  where a relaunch would only in the box the run parked in — why no other
   *  box would: the engine's own sentence, redacted. Absent where the launch
   *  would continue it in any box. */
  not_continuable?: string;
}

/** A page of a seat's executor sessions, the latest begun first. */
export interface ExecutorSessionsAnswer {
  handle: string;
  sessions: ExecutorSessionRow[];
  /** The cursor of the page after this one; absent on the last. */
  next_cursor?: string;
  /** Why words of it are missing: a turn of it held emails this reader may not
   *  read. The engine's own sentence, absent where none are. */
  emails_withheld?: string;
  read_level: string;
  position: LogPosition;
  /** False where the answering copy holds a record of the log it could not
   *  read, which may hold rows missing from this page. */
  complete: boolean;
}

/** What reading a session's object came to (`executorread.TranscriptStates`):
 *  `summary` is a row keeping no session whose newest summary is kept apart,
 *  its one entry, beside why the session is not kept. */
export type TranscriptState =
  "read" | "none" | "missing" | "unreadable" | "malformed" | "unsupported" | "summary";

/** Who an entry of a transcript is from (`executor.EntryKinds`): a note is
 *  one a person sent the run while it worked, a late call one of the work's
 *  calls that finished after the run that made it stopped waiting for it, and
 *  a wake a message somebody wrote about the work while it ran, each as the
 *  engine handed it to the run while it worked. */
export type TranscriptEntryKind =
  | "brief"
  | "note"
  | "late_call"
  | "wake"
  | "model"
  | "tool_call"
  | "tool_result"
  | "summary"
  | "unread";

/**
 * Why a page of a transcript ends before the transcript does
 * (`executor.TranscriptCuts`): at the most entries or bytes a page holds, with
 * more after it, or at the most one read takes, with nothing a later page could
 * add. Composed into the answer alone: the screen reads it off a page.
 */
type TranscriptCut = "entries" | "bytes" | "read";

/** One entry of a transcript, in the order the harness recorded it. */
export interface TranscriptEntry {
  kind: TranscriptEntryKind;
  /** When the harness recorded it, where its record says. */
  at?: string;
  /** The subagent whose transcript holds it; absent for the run's own. */
  thread?: string;
  /** The tool a call or a result is of. */
  tool?: string;
  /** A tool result the harness recorded as an error. */
  failed?: boolean;
  /** Redacted, and cut to the entry's bound where `cut` says so. */
  text: string;
  /** The size of what the whole text redacts to, at any length. Never the
   *  recorded size, which beside a text shown whole told how long each value
   *  its redaction took out was. */
  bytes: number;
  cut?: boolean;
  /** The text cut is the entry's end, marked at its start, never its opening:
   *  a kept summary's, whose last part says what to do next. */
  tail?: boolean;
}

/** What every read of a transcript is held to. */
interface TranscriptBounds {
  entries: number;
  bytes: number;
  entry_bytes: number;
  read_lines: number;
  read_bytes: number;
}

/** One turn's session and a page of its transcript. */
export interface ExecutorSessionAnswer {
  handle: string;
  session: ExecutorSessionRow;
  state: TranscriptState;
  /** Why no transcript is shown, wherever `state` is not `read`: the engine's
   *  own sentence, never anything the archive held. */
  why?: string;
  entries: TranscriptEntry[];
  /** The ordinal of the first of `entries` among the transcript's. */
  from: number;
  cut?: TranscriptCut;
  /**
   * The cursor the entries after these are read from; absent where none
   * follow. It names the capture it was read from and how the engine counts
   * entries, so the engine refuses it (`bad_params`) once the session is
   * captured again or a build counting otherwise answers: read the transcript
   * again from its start. A later page of a session whose object was released
   * since is answered as the first page would be, `none`.
   */
  next_cursor?: string;
  /** Why words of it are missing: a turn of it held emails this reader may not
   *  read. The engine's own sentence, absent where none are. */
  emails_withheld?: string;
  bounds: TranscriptBounds;
  /** How the session's row was read, as the list says it of its page. */
  read_level: string;
  position: LogPosition;
  complete: boolean;
}

/** How a session's harness keeps its plans and task lists
 *  (`executor.PlanKinds`): in files beside its record, which a person may
 *  reset; inside the record, read as its newest plan call and never reset; or
 *  nowhere a session carries. */
type PlanKind = "files" | "in_record" | "none";

/** One plan or task file, or the plan call that wrote one: the harness's
 *  model's words, redacted. */
export interface PlanFile {
  /** The file's name, relative to the harness's plan root. */
  path?: string;
  /** The call's tool, for a plan read from the record. */
  tool?: string;
  /** When the call was recorded. */
  at?: string;
  text: string;
  /** The size of its whole redaction, or as recorded where it was not read
   *  whole. */
  bytes: number;
  /** Its text is an opening of it, or none: past the read's bound. */
  cut: boolean;
}

/** What a read of a session's plans came to. */
export interface SessionPlans {
  kind: PlanKind;
  /** Why it holds no files, where `kind` is not `files`: the engine's words. */
  why?: string;
  resettable: boolean;
  /** Why a person may not reset them, where not. */
  not_resettable?: string;
  files: PlanFile[];
  /** Why `files` ends before the plans do. */
  cut?: TranscriptCut;
}

/** A conversation's newest plan reset. */
export interface PlansReset {
  by_kind: string;
  by: string;
  at: string;
  /** It landed after this session's turn read the conversation, so the next
   *  launch continuing it starts without these plans; false, these plans were
   *  written since. */
  pending: boolean;
  /** When a reset takes effect: the engine's sentence. */
  applies: string;
}

/** What every read of a session's plans is held to. */
interface PlansBounds {
  bytes: number;
  files: number;
}

/** One turn's session and its plans and task lists. */
export interface ExecutorSessionPlansAnswer {
  handle: string;
  session: ExecutorSessionRow;
  state: TranscriptState;
  /** Why no plans are read, wherever `state` is not `read`. */
  why?: string;
  plans: SessionPlans;
  /** Why the plans are missing — see [ExecutorSessionAnswer.emails_withheld]. */
  emails_withheld?: string;
  reset: PlansReset | null;
  bounds: PlansBounds;
  read_level: string;
  position: LogPosition;
  complete: boolean;
}
