/**
 * The meet's closed sets, as the engine names them (`internal/meet`'s
 * record), each held equal to the engine's by a gate (`internal/clientsource`).
 *
 * A REASON IS A SENTENCE HERE, and a reason a newer engine sends that this build
 * does not know is drawn as its own word rather than dropped: the wire types
 * keep each a string ([MeetReason] and its siblings, `protocol/meet.ts`).
 */

/** Why a called seat is not in a meet, keyed by the record's reason. */
export const MEET_REASONS = {
  // Why it could not be in it, decided when it was called.
  paused: "Its seat is paused.",
  company_held: "The company is on hold.",
  no_turn_engine: "No node runs its turns.",
  out_of_budget: "It is out of budget.",
  models_at_limit: "Its models are at their limit.",
  at_capacity: "Every run it may have at once is on other work.",
  no_room: "There is no room for another of its runs now.",
  busy_on_work: "Its run on this work can’t take a message now.",
  depth: "The chain of calls is already at its depth limit.",
  not_reachable: "The org chart doesn’t let the caller call it.",
  unavailable: "Whether it could join couldn’t be read.",
  no_node: "No node holds its seat.",
  conversation_held: "A person is holding the conversation its turn would continue.",
  finishing_work: "It is finishing its current work first.",
  saving_usage: "It is keeping what’s left of its usage for its current work.",
  // Why it left one it was in.
  ended: "Its run ended.",
  lost: "Its run was lost.",
  stopped: "Its run was stopped.",
  left: "It left.",
} as const satisfies Record<string, string>;

/** Where a seat stands in a meet. */
export const MEET_PARTICIPANT_STATES = ["called", "joined", "declined", "left"] as const;

/** Why a meet closed. */
export const MEET_CLOSE_REASONS = {
  outcome: "Closed with an outcome.",
  budget: "Its messages ran out before an outcome.",
  idle: "Nobody spoke in it for too long.",
  everyone_left: "Everyone left.",
} as const satisfies Record<string, string>;

/** A seat's answer to a meet's outcome. */
export const MEET_VERDICTS = ["confirm", "object"] as const;
