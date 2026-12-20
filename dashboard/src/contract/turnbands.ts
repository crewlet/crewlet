/**
 * The event types a turn's non-phase rows are sorted by, as the engine's wire
 * allows them — the sets `lib/turnstory.ts` files rows into, declared here
 * because which types can reach a turn's answer at all is a fact the ENGINE
 * owns.
 *
 * # A BAND ENTRY IS A QUERY PREDICATE, NOT A WISH
 *
 * Every row these sets sort came from ONE read: `EventLog.Turn` in
 * `internal/store/eventlog.go`, which is `WHERE turn_id = ?`. That column is
 * filled from the event's own top-level `turn_id` FIELD — `store.ExtractTags`
 * pulls it out of the marshalled envelope and `EventLog.Append` copies it
 * across — so a payload that declares no `turn_id` key writes an empty column,
 * never matches the predicate, and cannot reach the Turn screen however it is
 * banded. Naming one here is not a rule about where it goes: it is a promise
 * the wire cannot keep, and it fails EMPTY, which is the one way a panel
 * cannot say it is broken.
 *
 * Six types were named here that way. The three A2A audit records were the
 * loudest, because the "What else it did" band advertised "colleagues" on
 * their behalf and an A2A ask had never once appeared under it. The rest
 * carried the same defect quietly: `task_assigned` is the SCHEDULER's cron
 * fire, published before the turn it wakes exists, and `turn_trigger_skipped`
 * and `notification_skipped` are both records that NO turn ran.
 *
 * THE THREE A2A RECORDS WERE FIXED IN THE ENGINE rather than written off here,
 * and they are back: `internal/a2a/service.go` now stamps the publishing turn
 * on all three. The three still absent describe no single turn, which no
 * change to a payload can alter.
 *
 * `internal/events/types/turnbands_client_test.go` holds these sets against the
 * frozen wire contract, in both directions — so a band entry that can never
 * fill fails the build, and so does a kept-out type that GAINS a `turn_id` and
 * is therefore ready to come back. The second direction is what made this
 * repair land in one change instead of being noticed a release later.
 *
 * AND A THIRD: every type this build stores with a `turn_id` is placed here,
 * in a band or in ABSORBED. The residual band is for a type a NEWER build
 * publishes, which must still render; this build's own types get a decision in
 * the change that adds them, or they are drawn under "everything else" on every
 * turn — the flat list these sets were introduced to end.
 */

/**
 * Types that are ALREADY on the screen in a better form, and are therefore not
 * rows.
 *
 * Each names where it went instead — the point is that nothing is silently
 * dropped, and the next reader can check the claim.
 */
export const ABSORBED: Readonly<Record<string, string>> = {
  // Folded onto its own phase card as that phase's start instant.
  agent_phase_started: "the phase card it opens",
  // The phase cards themselves.
  agent_phase_completed: "its own phase card",
  // A launch of the executor's run: inside the card of the round that
  // launched it, its report, its spend and its activity.
  executor_collected: "its executor round's phase card",
  // Stream-only; never persisted, so it cannot be in a query answer anyway.
  agent_turn_progress: "the live phase card",
  // The stat strip, the header and the turn record.
  agent_turn_completed: "the turn's header and record",
  turn_completed: "the turn's header and record",
  // What auxiliary calls spent: the in-turn records as the Tokens fact's
  // "+N auxiliary".
  auxiliary_spend: "the Tokens fact",
};

/**
 * The engine talking about something going wrong — a turn the engine stopped,
 * a chain that fell through, a guard that fired, a refusal — and a turn a
 * PERSON stopped, which is the same question asked of the turn from outside:
 * why did it not finish? `agent_turn_stopped` names who paused the seat with
 * the stop. It is deliberately not in TURN_STOP below: its turn's completion
 * carries `stopped`, never `failed`, so there is no failure for it to double.
 *
 * These are the rows the old panel's subtitle promised ("fallbacks, guard
 * breaches") and — until the events behind them were given a producer and a
 * turn id — could never actually contain. Every one below publishes
 * `turn_id`, which is what puts it in the answer `lib/turnstory.ts` sorts. The
 * two still absent are on the kept-out roster in
 * `internal/events/types/turnbands_client_test.go`: a skipped trigger and a
 * skipped notification are both records that NO turn ran.
 */
export const WENT_WRONG: ReadonlySet<string> = new Set([
  "turn.guard_breach",
  "llm_unavailable",
  "budget_exhausted",
  "provider_fallback",
  // A fleet's move: what provider_fallback is for a seat on an LLM fleet.
  "llm_fleet_moved",
  "phase.tool_skill_blocked",
  "executor_failed",
  "agent_turn_stopped",
]);

/**
 * The three records `publishFailure` writes for a turn the engine STOPPED.
 *
 * A subset of WENT_WRONG, and the distinction is the whole of it: these are
 * the rows that describe the same stop `agent_turn_completed.failed` already
 * reports, so a reader counting problems must not count both. Everything else
 * in WENT_WRONG — a recovered provider fallback, a refused tool skill, a
 * failed launch — is an INDEPENDENT problem that happens to share a turn
 * with the stop. `executor_failed` is deliberately not here although it is
 * a failure: `internal/engine/telemetry.go` does not publish it, so it never
 * describes the turn's own stop.
 */
export const TURN_STOP: ReadonlySet<string> = new Set([
  "turn.guard_breach",
  "budget_exhausted",
  "llm_unavailable",
]);

/**
 * What the turn was given to work from: the work it opened on —
 * `agent_turn_started`, published before its context is gathered, carrying the
 * trigger that woke it and the item it is charged to, which the Context tab's
 * brief and the trail read and the Timeline starts its clock from — what its
 * prompt was assembled from before the first phase ran, a person's note it
 * was handed mid-turn — `agent_turn_steered`, which says whether the turn read
 * the note or ended first, drawn at the round or on the launch that read
 * it — a message about its work it was handed mid-turn — `agent_turn_joined`,
 * which says whether its run read the message or left it to a turn of its own —
 * and a person's hands in its browser mid-turn — `agent_turn_browser_held`,
 * drawn on the launch they held it in and in the trace's section of its own.
 */
export const GIVEN: ReadonlySet<string> = new Set([
  "agent_turn_started",
  "prefetch_summary",
  "prompt.size",
  "agent_turn_steered",
  "agent_turn_joined",
  "agent_turn_browser_held",
]);

/**
 * Work the turn did that is not a phase: an executor's launch, a delegation, a tool,
 * and asking a colleague.
 *
 * THE COLLEAGUE ROWS ARE BACK, and what changed is the wire rather than this
 * set. The three A2A audit records were named here for as long as this file
 * has existed while carrying no `turn_id`, so an ask was never once drawn
 * under this heading; they now carry the turn that published them
 * (`internal/a2a/service.go`), which is what puts them in `EventLog.Turn`'s
 * answer. One ask draws three rows — the channel, the brief, and the close —
 * and that is the exchange rather than noise: the brief is the question this
 * turn asked, and the close is the answer having arrived.
 *
 * A CLOSE WITH NO TURN BEHIND IT IS NOT ONE OF THESE. `a2a_channel_closed` has
 * a second producer — the maintenance sweep reaping a channel nobody answered
 * — which carries an empty turn id and therefore cannot be in any turn's
 * answer. That is the band working rather than a hole in it: a swept close is
 * precisely the statement that no turn finished.
 *
 * `executor_answered` is here beside the question it answers: a parked
 * executor's answer is work that happened to this turn between its two segments,
 * whichever route it came by.
 *
 * `executor_stopped` is here beside the completion it stands in for, and
 * NOT in WENT_WRONG: an executor a person stopped by pausing its seat ended because
 * somebody meant it to, and the turn's own `agent_turn_stopped` already says
 * who in that band — a second row there would count one stop twice.
 *
 * `task_assigned` was named here too and is a different mistake: it is the
 * SCHEDULER's cron fire — the wake that starts a turn — rather than work a
 * turn did. The trigger is already on the Turn screen, as the brief.
 *
 * A MEET'S ROWS are here as the colleague rows are: each records a change a
 * turn made to a meet it was in (its call, a join, a decline, a leave, a
 * message, the close, a verdict), stamped with that turn's id.
 *
 * `knowledge_read` is here for every one of its ways in, the two the ENGINE
 * chose (`prefetch`, `skill_injected`) as well as the three the model did. The
 * GIVEN band draws only the prefetch blocks and the prompt weights, so a row
 * filed there would go unrendered; here its summary names the pages and the
 * query, which is what a reader scanning a turn for "what did it look at" is
 * after.
 */
export const DID: ReadonlySet<string> = new Set([
  "executor_launched",
  "executor_asked",
  "executor_answered",
  "executor_finished",
  "executor_stopped",
  "skill_used",
  "knowledge_read",
  "a2a_channel_opened",
  "a2a_message_sent",
  "a2a_channel_closed",
  "meet_called",
  "meet_joined",
  "meet_declined",
  "meet_left",
  "meet_message_sent",
  "meet_closed",
  "meet_confirmed",
]);
