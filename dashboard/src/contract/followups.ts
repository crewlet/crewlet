/**
 * Pending follow-ups, as `seat_followups` sends a seat's and `followups_for_me`
 * every seat's that work for the reader: the later turns an agent scheduled
 * for itself (ADR-0212), each with when it fires, the turn that scheduled it
 * and whom that turn worked for.
 *
 * EXACTLY WHAT `internal/api/queries` SENDS, held there by
 * `TestTheFollowUpsScreenReadsWhatTheAnswerSends` in both directions, the two
 * unions the engine's own closed sets and the scope its fires are recorded
 * under the engine's. A task is the agent's model's words: a
 * screen shows it as plain text, never as markup.
 */

/**
 * The scope a follow-up's fire is recorded under in the schedules' history
 * (`types.ScheduleScopeFollowUp`), its id the follow-up's and its target the
 * seat it woke: a fire with no schedule page, read on its seat's Schedules.
 */
export const FOLLOWUP_SCOPE = "followup";

/**
 * Whom a turn worked for, in the engine's five words (`types.WorkingForKinds`):
 * `outsider` is somebody who wrote the agent an email, `nobody` a turn that
 * worked for nobody but its agent.
 */
type FollowUpWorkingForKind = "seat" | "credential" | "outsider" | "stranger" | "nobody";

/** Who scheduled a follow-up, in the engine's four words (`iam.ActorKinds`). */
type FollowUpScheduledByKind = "agent" | "human" | "operator" | "system";

/** Whom the scheduling turn worked for, which each fire works for in turn. */
export interface FollowUpWorkingFor {
  kind: FollowUpWorkingForKind;
  /** The requester's seat, for `seat`. */
  seat?: string;
  /** Every grant the scheduling turn held for that seat, for `seat`: no fire holds more. */
  grants?: string[];
  /**
   * The credential's login, and the apps the turn was held to, for `credential`;
   * for `outsider`, the conversation their email is in.
   */
  login?: string;
  apps?: string[];
  /**
   * The conversation of the email whose words came with the work, whomever it is for, or
   * `untold`: its fires write an email to nobody first.
   */
  words_of?: string;
}

/** One pending follow-up. */
export interface FollowUpRow {
  /** The agent seat that scheduled it, whose turns it fires. */
  handle: string;
  id: string;
  /** The turn that scheduled it. */
  turn_id: string;
  /** The conversation each fire continues: the scheduling turn's, or "" for its own. */
  conversation_key: string;
  /** What to do then, "" where its turn held emails the reader may not read. */
  task: string;
  /** What that turn held of its agent's emails, absent for none. */
  emails?: string;
  /** A one-shot's instant; null for a recurrence, which has `cron`. */
  at: string | null;
  cron?: string;
  /** The zone `cron` reads in; absent is UTC. */
  timezone?: string;
  /** When it fires no more: a one-shot's own instant. */
  until: string;
  next_fire: string;
  /** Its last fire, null before its first. */
  last_fire: string | null;
  /** Always set: a follow-up always names whom it works for. */
  working_for: FollowUpWorkingFor;
  scheduled_by: string;
  scheduled_by_kind: FollowUpScheduledByKind;
  scheduled_at: string;
}

export interface FollowUpsAnswer {
  handle: string;
  followups: FollowUpRow[];
  /** Why a task of it is missing, in the engine's sentence; absent where none is. */
  emails_withheld?: string;
}

/** A page of every seat's follow-ups working for the reader, by seat then id. */
export interface FollowUpsForMeAnswer {
  followups: FollowUpRow[];
  /** The page after this one; absent on the last. */
  next_cursor?: string;
  /** See [FollowUpsAnswer.emails_withheld]. */
  emails_withheld?: string;
}
