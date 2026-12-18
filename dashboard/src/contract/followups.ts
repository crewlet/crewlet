/**
 * A seat's pending follow-ups, as `seat_followups` sends them: the later turns
 * its agent scheduled for itself (ADR-0212), each with when it fires, the turn
 * that scheduled it and whom that turn worked for.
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
 * Whom a turn worked for, in the engine's four words (`types.WorkingForKinds`):
 * `nobody` is a turn that worked for nobody but its agent.
 */
type FollowUpWorkingForKind = "seat" | "credential" | "stranger" | "nobody";

/** Who scheduled a follow-up, in the engine's four words (`iam.ActorKinds`). */
type FollowUpScheduledByKind = "agent" | "human" | "operator" | "system";

/** Whom the scheduling turn worked for, which each fire works for in turn. */
export interface FollowUpWorkingFor {
  kind: FollowUpWorkingForKind;
  /** The requester's seat, for `seat`. */
  seat?: string;
  /** Every grant the scheduling turn held for that seat, for `seat`: no fire holds more. */
  grants?: string[];
  /** The credential's login, and the apps the turn was held to, for `credential`. */
  login?: string;
  apps?: string[];
}

/** One pending follow-up. */
export interface FollowUpRow {
  id: string;
  /** The turn that scheduled it. */
  turn_id: string;
  /** The conversation each fire continues: the scheduling turn's, or "" for its own. */
  conversation_key: string;
  task: string;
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
}
