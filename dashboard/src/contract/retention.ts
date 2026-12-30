/**
 * The retention report's closed sets — the states a report row names where a
 * number alone would read as a position. Each is `statelog`'s, held to it in
 * both directions by
 * `internal/statelog.TestTheDashboardKnowsEveryRetentionReportState`: a state
 * the engine sends and this union does not name is drawn as nothing, and one
 * named here that the engine never sends is a branch nothing can reach.
 */

/**
 * What a domain's floor is — `statelog.TrimFloorStates`. `none_at_generation`
 * is the stretch after a reanchor before the trim's first tick on the adopted
 * stream, when there is no floor to print and a zero would read as one.
 */
export type RetentionTrimFloorState = "published" | "none_at_generation" | "unreadable";

/**
 * Which finding is behind a `wrong_stream` — `statelog.IdentityCauses`. One
 * word refuses for five facts, each with its own remedy.
 */
export type RetentionIdentityCause =
  "recreated" | "ahead_of_log" | "log_diverged" | "read_before" | "generation_passed";

/**
 * A node's position generation against its domain's —
 * `statelog.GenerationStates`. Only `current` compares with the log's
 * sequences: a position from a generation the log has left is a number in a
 * space that no longer exists.
 */
export type RetentionGenerationState = "current" | "left" | "ahead" | "unknown";

/**
 * How one node's rows stand to a log that lost records: `statelog.RowsStandings`.
 * `within` holds nothing that the log lost, and `unread` is a node whose row can't be read; the
 * others hold some of it.
 */
export type RetentionRowsStanding =
  "within" | "past_end" | "other_history" | "other_stream" | "unread";

/**
 * The six terms of a domain's trim, by the names the engine, the CLI and the
 * retention guide use: `statelog.TermNames`. A term this union does not name
 * would be drawn with no words of its own.
 */
export type RetentionTermName =
  "applied" | "min_hold" | "backup_floor" | "snapshot_floor" | "feed_ack_floor" | "age_floor";

/**
 * How many donors a domain must offer a snapshot from before the trim's
 * `snapshot_floor` term stops holding the log (`statelog.SnapshotDonorsRequired`,
 * D72): the number an operator has to fix when the banner names that term.
 */
export const SNAPSHOT_DONORS_REQUIRED = 2;
