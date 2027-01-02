// The event-type taxonomy: which category each type is filed under, and which
// types are deliberately kept out of the durable log.
//
// IT LIVES HERE, in the package that owns the type registry, because two
// packages consume it and neither may import the other: internal/store writes
// the row and internal/observe decides what reaches the activity feed, and
// internal/observe already imports internal/store. It was two identical maps
// in those two packages, with nothing asserting they agreed — so a type placed
// in one and forgotten in the other would be written to the store and never
// shown, or shown and never written, with no test anywhere able to see it.

package events

import (
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/toolname"
)

// RateAuthor names WHO DECIDES HOW OFTEN a type is published — never who
// publishes it, which is always this engine, and never who the event is about.
//
// It is a property of the TYPE because it is a property of the type's
// publisher: the loop, the delivery or the write that each occurrence follows
// from. The whole of what the engine can do about volume is decide what to
// record, and that decision needs to know whose hand is on the tap.
type RateAuthor string

const (
	// RateEngine is a rate this company's own work sets: a turn, a tick, a
	// duty, a schedule. Bounded by what the engine is doing, which is
	// bounded by the seats, budgets and caps an operator configured.
	RateEngine RateAuthor = "engine"

	// RateAuthenticated is a rate an ADMITTED caller sets — an operator
	// holding a token, a seat, a webhook delivery whose signature or shared
	// token verified. Unbounded in principle and attributable in practice:
	// there is a credential to revoke and an identity on the row, which is
	// the whole difference from RateAnonymous.
	RateAuthenticated RateAuthor = "authenticated"

	// RateAnonymous is a rate ANYBODY WHO CAN REACH THE LISTENER sets, with
	// no credential and no identity — a failed login, a refused signature,
	// a request to a route that does not exist.
	//
	// NO TYPE WITH THIS AUTHOR MAY BE CATEGORISED, which is the admission
	// rule [AdmissionViolations] enforces: the node estate is a local file
	// on a disk an operator sized, and a row per attempt hands the size of
	// it to whoever is making the attempts. What such a fact belongs on is
	// a metrics counter, with a COALESCED event — per source, per minute,
	// published by the engine's own loop and therefore RateEngine — as the
	// durable record.
	RateAnonymous RateAuthor = "anonymous"
)

// Valid reports whether a is one of the three authors.
//
// The zero value is not one, deliberately: an entry that states no author is
// not a claim that its rate is bounded, and [AdmissionViolations] reports it
// exactly as it reports an anonymous one.
func (a RateAuthor) Valid() bool {
	switch a {
	case RateEngine, RateAuthenticated, RateAnonymous:
		return true
	default:
		return false
	}
}

// placement is what the taxonomy knows about one CATEGORISED type: the
// category its rows are filed under, and who authors its rate.
//
// Two fields rather than a bare category string, because admission asks two
// questions and only one of them was ever written down. The second is checked
// rather than remembered — see [AdmissionViolations].
type placement struct {
	category string
	rate     RateAuthor
}

// ExclusionCause is WHY a type is kept out of the node estate, as a value.
//
// It sits beside the sentence rather than replacing it, because the two have
// different readers: a person needs the sentence, and a WALK cannot infer
// intent from one. "This is already a row" and "an unauthenticated caller sets
// this rate" are the same English shrug to a regexp and two different
// decisions to the engine — and only one of them is a rule a test can hold a
// later change to.
type ExclusionCause string

const (
	// CauseAlreadyRecorded is a type whose FACT is already a row, written
	// by something else under its own id. What this type carries is the
	// wake, or the nudge, that the row produced.
	CauseAlreadyRecorded ExclusionCause = "already_recorded"

	// CauseIntermediate is a state of a row the log also holds FINISHED.
	// Persisting it fills the log with the middles of things it has the
	// ends of.
	CauseIntermediate ExclusionCause = "intermediate_state"

	// CausePlacement is a fact about SCHEDULING rather than about the
	// company: which node is running a seat this minute. The live seat
	// state is what answers it.
	CausePlacement ExclusionCause = "placement"

	// CauseSampled is a periodic SNAPSHOT of a value something else
	// answers exactly — a tick's reading of a counter, not a change to it.
	CauseSampled ExclusionCause = "periodic_snapshot"

	// CauseAnonymousRate is a type whose rate an unauthenticated caller
	// authors ([RateAnonymous]). The per-occurrence fact belongs on a
	// metrics counter; what reaches the estate is the coalesced event the
	// engine's own loop publishes.
	CauseAnonymousRate ExclusionCause = "anonymous_rate"
)

// Valid reports whether c is a declared cause.
func (c ExclusionCause) Valid() bool {
	switch c {
	case CauseAlreadyRecorded, CauseIntermediate, CausePlacement,
		CauseSampled, CauseAnonymousRate:
		return true
	default:
		return false
	}
}

// ExclusionCauses is every declared cause, sorted. Exported so a docs guard
// reads the same vocabulary the engine files exclusions under.
//
// Sorted HERE rather than written in order, because the declaration order is
// the order the causes make sense in to a reader and the two would drift the
// first time one was added.
func ExclusionCauses() []ExclusionCause {
	return slices.Sorted(slices.Values([]ExclusionCause{
		CauseAlreadyRecorded, CauseIntermediate, CausePlacement,
		CauseSampled, CauseAnonymousRate,
	}))
}

// Exclusion is why a type is kept out of the node estate: the typed cause a
// walk reads, and the sentence a person does.
type Exclusion struct {
	// Cause is the decision, as a value.
	Cause ExclusionCause

	// Reason is the same decision as prose, for whoever is looking for the
	// type and not finding it. It says what holds the fact instead.
	Reason string
}

// categories maps an event type to its dashboard category.
//
// THE MAP IS THE ADMISSION LIST. A type that is not here is not written to the
// event store and does not reach the activity feed: the live projection keys
// "is this a persisted event" on the category being non-empty, so an absent
// entry is a silent drop in both places. Exclusions are therefore deliberate
// and stated, never gaps.
//
// EVERY ENTRY ALSO STATES WHO AUTHORS ITS RATE: admission is also "can somebody
// outside this company decide how much of it there is". See [RateAuthor] and
// [AdmissionViolations]. A type in [unfed] is persisted like every other entry
// and kept out of the activity feed.
var categories = map[string]placement{
	// Lifecycle: the org coming and going, plus the config changes an
	// operator is most likely to go looking for after the fact — and the
	// runtime audit, which is the same question asked of everything else
	// a person did to the company through a running node: every operator
	// tool call that is not a proven read, and every backup. A seat
	// coming and going is not here: agent_spawned and agent_terminated are
	// live-only, and [excluded] says why.
	"org_started":               {"lifecycle", RateEngine},
	"org_stopped":               {"lifecycle", RateEngine},
	"config_revision_activated": {"lifecycle", RateAuthenticated},
	"config_revision_applied":   {"lifecycle", RateAuthenticated},
	"operator_acted":            {"lifecycle", RateAuthenticated},
	// The runtime audit's record of a call that kept the caller's OWN
	// bookkeeping (a read cursor, an inbox's marks, their pins): persisted
	// beside every other audit record and NOT FED, see [unfed].
	"own_record_marked": {"lifecycle", RateAuthenticated},
	"backup_requested":  {"lifecycle", RateAuthenticated},
	// The repair of every damaged repository copy, asked for by a person or by
	// the Advisor.
	"code_repair_requested": {"lifecycle", RateAuthenticated},
	// A node a person told to restart, to drain or to start.
	"node_ordered": {"lifecycle", RateAuthenticated},
	// A server that joins: its code, whoever lets it in or ends that, and its settings given to it, which only one that was let in asks
	// for. NOT FED: see [unfed].
	"node_join_acted": {"lifecycle", RateAuthenticated},
	// What the whole fleet has one value of, its settings and the key that it encrypts under, changed by a person or by the
	// engine. NOT FED: see [unfed].
	"fleet_settings_changed": {"lifecycle", RateAuthenticated},
	"object_store_given_up":  {"lifecycle", RateAuthenticated},
	"fleet_key_acted":        {"lifecycle", RateAuthenticated},
	// A backup a node took by itself, or failed to, and its test restore of one:
	// the ENGINE's, on its own schedule, and NOT FED: see [unfed].
	"scheduled_backup_ended": {"lifecycle", RateEngine},
	"backup_tested":          {"lifecycle", RateEngine},
	// What a node runs on that is not what it was, which the node finds itself. NOT
	// FED: see [unfed].
	"node_changed": {"lifecycle", RateEngine},
	// A person's gesture on a model (Settings › Models & Fleets): a check, a retry,
	// a credential test or write, a device sign-in, a host login read.
	"model_acted": {"lifecycle", RateAuthenticated},
	// A person's gesture on an MCP server (Settings › MCP & tools): a
	// restart, on every node or one seat's instance.
	"mcp_server_acted": {"lifecycle", RateAuthenticated},
	// A seat trusting a repository's harness config in its run, or a seat or
	// person revoking it: FED, since a lead acts on what a seat now loads.
	"repo_config_trust_acted": {"lifecycle", RateAuthenticated},
	// An administrator's compliance read of a person's assistant
	// conversation (D06), with the reason they gave.
	"assistant_conversation_read": {"lifecycle", RateAuthenticated},
	// A person's Dashboard Assistant turn: the runtime audit of the reads
	// it made as them, one row per segment, never its content.
	"assistant_turn_completed": {"lifecycle", RateAuthenticated},
	// A person's watch of a seat's browser, recorded as it starts and as it
	// ends, NOT FED: see [unfed].
	"executor_browser_watched": {"lifecycle", RateAuthenticated},
	// A person taking a seat's browser, letting it go, or losing it at a
	// renewal: FED, since each is a gesture a lead acts on, at the pace of a
	// person's hand.
	"executor_browser_controlled": {"lifecycle", RateAuthenticated},
	// A person pausing and resuming a seat — the change itself, published
	// once by the writer whose compare-and-set won. Beside the runtime
	// audit rather than folded into it: operator_acted records that a call
	// was made, and these what it changed about the company, so a pause
	// taken and a pause refused as already taken read differently.
	"seat_paused":  {"lifecycle", RateAuthenticated},
	"seat_resumed": {"lifecycle", RateAuthenticated},
	// A person resetting a seat's conversation's plans, published once its
	// record lands, at the pace of a person's hand.
	"session_plans_reset": {"lifecycle", RateAuthenticated},
	// A person deleting what a seat's harness keeps, likewise.
	"seat_memory_deleted": {"lifecycle", RateAuthenticated},
	// An access sync putting back a seat's level or scope that somebody
	// changed at a vendor. The ENGINE authors it, once per restore, on the
	// integration loop's own cadence: a person at the vendor can cause one,
	// and cannot make more of them than there are syncs.
	"seat_access_drift_restored": {"lifecycle", RateEngine},
	// A seat's extra grant asked for, granted, declined, removed, lapsed or
	// refused: one per change, each bounded by a person's save or answer, an
	// agent's request (one per turn's call) or the integration loop's pass.
	"seat_grant_changed":    {"lifecycle", RateAuthenticated},
	"agent_capability_told": {"lifecycle", RateEngine},

	// Task: work reaching a seat — including a detached executor, which
	// is the execution of one, and a schedule firing, which creates one.
	//
	// THERE IS NO TASK LIFECYCLE HERE. The five that were — created,
	// started, completed, failed, delegated — described an engine-owned
	// task object Worklet replaced, and none of them ever had a
	// publisher. Work's own record is the tracker's log, its history rows
	// and its change feed.
	"task_assigned": {"task", RateAuthenticated},
	// The work pickup's wake: one per idle seat, item and version, on the
	// engine's own loop.
	"work_pickup": {"task", RateEngine},
	// A delegate's wake: one per delegate of each held request, published
	// once its run is parked (ADR-0125).
	"delegated_review":  {"task", RateEngine},
	"executor_launched": {"task", RateEngine},
	"executor_asked":    {"task", RateEngine},
	"executor_finished": {"task", RateEngine},
	// A job's harness's own passes after its turn, over (ADR-2865).
	"executor_passes_over": {"task", RateEngine},
	// A run settled WITHOUT its turn resuming. Categorised beside the
	// completion rather than kept live-only: this is the durable record
	// that a turn was lost, and it is the one an operator goes looking for
	// after the fact — a live-only failure would be swept before anybody
	// asked why the work never came back.
	"executor_failed": {"task", RateEngine},
	// A run a PERSON ended by pausing its seat with a stop. Kept for the
	// same reason as the loss beside it — it is the record of why the work
	// never came back — and apart from it, because a stop is not a failure.
	"executor_stopped": {"task", RateEngine},
	// What an answer to a run's question became, on either route. The chat
	// route left no record at all, so this is the only account of whether a
	// person's reply resumed the run, found it already answered, or found it
	// gone — and of who gave it.
	"executor_answered":    {"task", RateAuthenticated},
	"scheduled_task_fired": {"task", RateEngine},
	// A fire that waited in its seat's inbox and was not run, because a
	// later fire of the same schedule ran in its place.
	"scheduled_fire_superseded": {"task", RateEngine},

	// A meet's record changing, one row per write (internal/meet), its
	// words redacted where the row is built.
	"meet_called":         {"meet", RateEngine},
	"meet_joined":         {"meet", RateEngine},
	"meet_declined":       {"meet", RateEngine},
	"meet_left":           {"meet", RateEngine},
	"meet_message_sent":   {"meet", RateEngine},
	"meet_closed":         {"meet", RateEngine},
	"meet_done":           {"meet", RateEngine},
	"meet_outcome_posted": {"meet", RateEngine},

	// Nothing in Crewlet publishes these four. DACI discussion is
	// behavioural guidance carried on the org's own chat surfaces, and a
	// decision somebody must make is a structured ask on a work item
	// (ADR-0023) — a tracker record whose wakes are the tracker's own
	// `asked` and `answered`, not an event of this category. They stay
	// mapped as the seam an extension writes through, and they are why the
	// dashboard has a `decision` category to filter on at all.
	"decision_requested":     {"decision", RateEngine},
	"decision_resolved":      {"decision", RateEngine},
	"contribution_requested": {"decision", RateEngine},
	"contribution_received":  {"decision", RateEngine},

	// Notification: what arrived from outside, and what the engine decided
	// to do about it. Coalescing and a ledger-skipped redelivery are here
	// because operators watch when and how hard batching kicks in — and
	// because the entire point of emitting a skipped trigger is that it
	// should not be invisible.
	"external_notification":   {"notification", RateAuthenticated},
	"notification_skipped":    {"notification", RateAuthenticated},
	"notifications_coalesced": {"notification", RateAuthenticated},
	"turn_trigger_skipped":    {"notification", RateAuthenticated},
	// A wake the quiet rule held: an agent seat a change told and did not
	// wake. Stored for the turn ledger's held count, and never fed.
	"wake_held": {"notification", RateAuthenticated},

	// Webhook: one inbound delivery presented to one seat by a webhook route. Its
	// own category rather than `notification`, because it records what ARRIVED,
	// before anything was decided about it, and the integration counts read
	// exactly this set. The row is filed under the delivery's own label rather
	// than this type (internal/observe), so this is the one type whose rows never
	// carry its name.
	"inbound_delivery": {WebhookCategory, RateAuthenticated},

	// System: the engine talking about itself. A turn's start is stored
	// beside its completion, because the pair is what bounds a turn in
	// history: a turn that began and never finished is a start with no
	// completion, and a reader can only see that if both are rows. A
	// person's note to a running turn is AUTHENTICATED-rated: whoever sent
	// it holds a credential, and how many they send is theirs to decide; so
	// is a person's hold of a turn's browser, each one a take of theirs.
	"budget_exhausted":         {"system", RateEngine},
	"llm_unavailable":          {"system", RateEngine},
	"agent_turn_started":       {"system", RateEngine},
	"agent_turn_completed":     {"system", RateEngine},
	"agent_turn_stopped":       {"system", RateEngine},
	"agent_turn_steered":       {"system", RateAuthenticated},
	"agent_turn_browser_held":  {"system", RateAuthenticated},
	"agent_turn_joined":        {"system", RateEngine},
	"agent_phase_started":      {"system", RateEngine},
	"agent_phase_completed":    {"system", RateEngine},
	"phase.tool_skill_blocked": {"system", RateEngine},
	"prompt.size":              {"system", RateEngine},
	"turn.guard_breach":        {"system", RateEngine},
	"provider_fallback":        {"system", RateEngine},
	"seat_provider_parked":     {"system", RateEngine},
	"seat_provider_released":   {"system", RateEngine},
	// An LLM fleet's moves and waits, bounded by the seat jobs on it.
	"llm_fleet_moved": {"system", RateEngine},
	"llm_fleet_full":  {"system", RateEngine},
	"llm_fleet_room":  {"system", RateEngine},
	// A node taking a seat and letting it go: one per tenure's start and
	// end, bounded by the seat host's claims, drains and rebalances. Stored,
	// because how long no node held a seat is read back from them.
	"seat_placed":   {"system", RateEngine},
	"seat_released": {"system", RateEngine},
	// One launch of an executor's run, as its collection read it: the
	// executor's spend and its run's own account, stored beside the phase
	// records of the round that launched it.
	"executor_collected": {"system", RateEngine},

	// Auth: who signed in and how, what ended a session, what changed
	// about what a person may do, and whether a record on a fleet log was
	// written by the fleet at all. The live half of a trail whose durable,
	// fleet-wide half is `iam_history` — see internal/events/types' auth.go.
	//
	// EVERY RATE HERE IS SOMEBODY THIS ENGINE ALREADY TRUSTS. A failed
	// sign-in is authored by whoever can reach the listener, so it is a
	// metrics counter, not a type; the row is iam_login_failures, one per
	// client per minute, paced by the engine's flush loop. The two signature
	// verdicts are engine-rated likewise: a key id is whatever a frame says,
	// so each (domain, key id) is reported once, under a cap on distinct ids.
	"iam_session_started":    {"auth", RateAuthenticated},
	"iam_session_ended":      {"auth", RateAuthenticated},
	"iam_login_failures":     {"auth", RateEngine},
	"iam_stepup_completed":   {"auth", RateAuthenticated},
	"iam_credential_minted":  {"auth", RateAuthenticated},
	"iam_credential_revoked": {"auth", RateAuthenticated},
	"iam_device_added":       {"auth", RateAuthenticated},
	"iam_device_removed":     {"auth", RateAuthenticated},
	"iam_grants_changed":     {"auth", RateAuthenticated},
	"iam_recovery_code_used": {"auth", RateAuthenticated},
	// AUTHENTICATED because only a caller the password admitted can
	// reach a second factor, and a row is written only by the wrong code
	// that takes a person's curve back up to its ceiling — never while a
	// run is held there — so at most CurveSteps a window per person on
	// each node: the rate is bounded by whose passwords are known to
	// somebody guessing, never by what a stranger can send.
	"iam_second_factor_throttled": {"auth", RateAuthenticated},
	"iam_mfa_reset":               {"auth", RateAuthenticated},
	"iam_invitation_cancelled":    {"auth", RateAuthenticated},
	"iam_password_changed":        {"auth", RateAuthenticated},
	"iam_password_reset_issued":   {"auth", RateAuthenticated},
	// AUTHENTICATED by the link it spends: written only once a secret this
	// engine minted proved itself and set a password, and a link sets one
	// password — a spent one opens nothing again.
	"iam_password_reset":            {"auth", RateAuthenticated},
	"iam_session_generation_bumped": {"auth", RateAuthenticated},
	"statelog_record_unverifiable":  {"auth", RateEngine},
	"statelog_record_tampered":      {"auth", RateEngine},
	// What auxiliary calls cost, coalesced per key per flush — PERSISTED
	// and NOT FED: see [unfed].
	"auxiliary_spend": {"system", RateEngine},
	// A read of a `visibility: unit` repository's contents — a fetch that
	// carried a pack, a code tool's answer — PERSISTED, since the usage
	// domain derives "who read it" from these rows, and NOT FED: see
	// [unfed]. AUTHENTICATED-rated: every one is a read the guard admitted
	// and the repository's grant allowed, so its pace is set by the
	// credentials and seats the company holds — a token's builds, a seat's
	// turns — never by a stranger.
	"code_fetched": {"system", RateAuthenticated},
	// An attempt of a check of a commit ENDED, as its row keeps the ending —
	// PERSISTED, since a node's day counts it from these rows, and NOT FED:
	// see [unfed]. AUTHENTICATED-rated: an attempt follows from a push the
	// guard admitted — a seat's, a person's, a token's — so its pace is set
	// by the credentials and seats the company holds, bounded by the cells
	// that run checks.
	"code_check_finished": {"system", RateAuthenticated},
	// A change a merge record merged into its branch, its gate held or a
	// person's override recorded — PERSISTED and FED: a merge is what a
	// person watching the company's work wants to see happen, one a change.
	// AUTHENTICATED-rated: every one is a merge a seat's or a person's
	// credential asked, its pace set by the changes they open.
	"change_merged": {"system", RateAuthenticated},
	// A change opened, and a review of one given — PERSISTED, since the
	// owner's and the reviewer's seat days count them from these rows
	// (changes_opened, reviews_given, findings_received), and FED: each is
	// one a change or one a review, a turn's result at most, so fewer than
	// the turns the feed already carries beside them. AUTHENTICATED-rated:
	// each is a write a seat's or a person's credential asked.
	"change_opened":    {"system", RateAuthenticated},
	"review_submitted": {"system", RateAuthenticated},
	// An entry a merge queue put out — a failed check, a conflict, a gate no
	// longer met, a moved head — PERSISTED and FED: an ejection is what the
	// change's authors and its enqueuer act on, beside the merge it did not
	// become. AUTHENTICATED-rated: every one ends an enqueue a seat's or a
	// person's credential asked, at most one ejection an enqueue.
	"code_queue_ejected": {"system", RateAuthenticated},
	"code_target_broken": {"system", RateAuthenticated},
	// A push mirror's push, by the repository's home: PERSISTED, UNFED — the
	// audit of what the company published to another host, which nobody acts
	// on. ENGINE-rated: the home pushes on its own schedule, at most one push
	// a repository at a time.
	"code_mirror_pushed": {"system", RateEngine},
	// An import's end, by the repository's home: PERSISTED, UNFED — the audit
	// of where a repository's contents came from. ENGINE-rated: the home ends
	// each import once, on its own, at most one import a repository at a
	// time; a person's import only asks for one, a create of one repository.
	"code_imported": {"system", RateEngine},
	// An expunge's commit, by the repository's maintainer: PERSISTED, UNFED —
	// the audit of what left a repository. ENGINE-rated: the maintainer
	// commits at most one expunge a repository at a time, weekly on its own
	// schedule; a person's purge only asks for the next one, and two purges
	// asked before it begins are one.
	"code_expunged": {"system", RateEngine},

	// Turn: the turn's record, the turn-start prefetch and the tool skill
	// loads, grouped so a dashboard's category filter can include or
	// exclude all of that traffic with one toggle.
	"turn_completed":   {"turn", RateEngine},
	"prefetch_summary": {"turn", RateEngine},
	"skill_used":       {"turn", RateEngine},
	// A seat reading the knowledge base, stored beside the skill loads it
	// generalises: which pages the company's staff actually open is the
	// question a knowledge base is curated against.
	"knowledge_read": {"turn", RateEngine},
}

// excluded are the types deliberately kept OUT of the event store, each with
// its CAUSE and the reason in full. A map to [Exclusion] because an exclusion
// and an oversight look identical from outside (a type published, then gone);
// the written reason tells them apart, the completeness test prints it, and the
// cause is the form [AdmissionViolations] can walk.
//
// A per-request authorization decision and a session touch have NO TYPE, so
// they are not entries: nothing publishes them, and a registered type with no
// producer reads like one whose publisher was lost. They are out for volume (a
// fact about a poll, not the company) and for being a clock, not an event. The
// walk does NOT hold them out: both come from an admitted caller, so a type
// would be [RateAuthenticated]. Adding one is a reviewed diff; no test stops it.
var excluded = map[string]Exclusion{
	"agent_turn_progress": {Cause: CauseIntermediate, Reason: "fires as each LLM round opens, answers and runs its tools, as a live-only signal; the " +
		"matching agent_phase_completed is its durable record, so persisting " +
		"this would fill the log with intermediate states of rows it also " +
		"holds finished"},
	"agent_spawned": {Cause: CausePlacement, Reason: "placement moves a seat between nodes on every " +
		"rebalance, so a durable row per claim would fill the audit log with " +
		"a fact about SCHEDULING rather than about the company. The live seat " +
		"state is what asks 'is this seat running, and where'"},
	"agent_terminated": {Cause: CausePlacement, Reason: "the counterpart of agent_spawned, and excluded for " +
		"the same reason; it is what returns a released seat to `terminated` " +
		"on a live screen rather than leaving it showing whatever it last did"},
	"meet_start": {Cause: CauseAlreadyRecorded, Reason: "the call is already a row (meet_called) and its first " +
		"message another (meet_message_sent). This event is the command that starts a called seat's turn, " +
		"on the seat's control topic, carrying the words the rows hold redacted"},
	"meet_message": {Cause: CauseAlreadyRecorded, Reason: "the message is already a row (meet_message_sent). " +
		"This event is the wake it puts on each addressee's inbox, one per seat, so categorising it would " +
		"write a row per recipient saying the same thing"},
	"seat_inbox_waiting": {Cause: CauseSampled, Reason: "a SNAPSHOT of what waits in the inboxes of the seats " +
		"one node holds, published on a five-second tick when a count moved and " +
		"every thirty seconds when none did, so a durable row per report would be " +
		"readings the next report supersedes; the live projection holds the " +
		"current one"},
	"budget_meters": {Cause: CauseSampled, Reason: "a SNAPSHOT of the shared token counters, published by " +
		"every node on a 15-second tick and at once when a budget window first " +
		"refuses a charge, so a durable row per report is about " +
		"two million a year per node to answer a question the live projection " +
		"and the budgets query answer for free. What the audit log holds instead is " +
		"the spend the counter is charged with, recorded per phase in the " +
		"agent_phase_completed rows, per executor launch in the " +
		"executor_collected rows and per auxiliary purpose in the " +
		"auxiliary_spend rows internal/tokens aggregates, so \"what did " +
		"we spend last month\" is answerable and \"what was the counter " +
		"reading at 14:03:15\" is not a question anybody asks"},
	"tool_skill_page_changed": {Cause: CauseAlreadyRecorded, Reason: "a NUDGE between nodes that one tool-skill " +
		"page moved, and the delivery that caused it is already a row, " +
		"written by the webhook receiver. What a skill change did to a " +
		"registry is a log line on each node, so a durable row per node " +
		"would record the same edit once for the wiki and again for every " +
		"member of the fleet"},
	"operator_tools_changed": {Cause: CauseAlreadyRecorded, Reason: "a NUDGE between nodes that one node built its " +
		"operator catalogue again, so every node tells the MCP clients " +
		"listening on it to list their tools again. The apply that moved the " +
		"catalogue is already a row (config_revision_applied), and a durable " +
		"row per node per rebuild would record one revision once more per " +
		"member of the fleet"},
	"executor_answer_given": {Cause: CauseAlreadyRecorded, Reason: "the WAKE an answer by turn puts on the seat's " +
		"inbox, and never a turn. What the answer became is " +
		"executor_answered, and that a person gave it is their " +
		"operator_acted row, so categorising this would write a third row " +
		"for one answer — the reason meet_message is kept out above"},
	"executor_wait_over": {Cause: CauseAlreadyRecorded, Reason: "the WAKE the engine puts on the seat's " +
		"control topic once a parked run's wait is over, and never a turn. " +
		"The run's carrying on is its own executor_launched row, so " +
		"categorising this would record the run twice"},
	"custody_batch": {Cause: CauseAlreadyRecorded, Reason: "a CARRIER, not an event: a node without `data` keeps " +
		"no event log, so it publishes its events in batches and one data " +
		"node writes each event inside as the row it is (ADR-0025). A row " +
		"for the batch would describe the transport and repeat every event " +
		"in it — and on the node that published it, it would be handed to " +
		"custody in a batch of its own"},
	"event_recorded": {Cause: CauseAlreadyRecorded, Reason: "a data node's WORD that its event log wrote " +
		"the row of a type a screen asks for again (events.Announced), published once the row " +
		"can be read. The row it names is the record, so a row for the word would record that " +
		"write beside it"},
	"raw_webhook": {Cause: CauseAlreadyRecorded, Reason: "the delivery is ALREADY a row: the webhook " +
		"receiver publishes inbound_delivery beside it, filed under the " +
		"provider's own label with the provider's bytes as its payload. This " +
		"event is the wake the edge publishes for the " +
		"transports to route, so categorising it would write a second row per " +
		"delivery saying the same thing under a different id"},
}

// unfed are the PERSISTED types the activity feed does not carry, each with the
// reason. The feed is a ring of a few hundred rows (livestate.EventFeedLimit)
// for the WHOLE COMPANY, so accounting rows would crowd out the events a
// watcher is there for. A projection skipping them alone would leave the
// startup seed (read back from the store) disagreeing with the stream, so every
// feed read asks [KeptOutOfFeed]: the ring, the seed, and the views scrolling
// on from it, which pass `feed_only` (store.ListQuery.FeedOnly). An unfed type
// is still a categorised row, listed by every read not asking for the feed's
// rows (type filter, turn, trace, work key); the history scatter carries
// `feed_only` (internal/eventfan) and each node applies this list.
var unfed = map[string]string{
	"executor_browser_watched": "AN AUDIT, NOT ACTIVITY: one start and one end per person's " +
		"watch of an agent's browser, opened and closed as fast as a person scrolls past a " +
		"run's panel, faster than a feed is read. The Audit log keeps every one, read with " +
		"every other runtime audit record",
	"scheduled_backup_ended": "AN AUDIT, NOT ACTIVITY: a node backing itself up, " +
		"several times a day on each of them with nobody asking. What a person acts " +
		"on is a backup that is overdue, which an alarm says whatever a feed carried",
	"backup_tested": "AN AUDIT, NOT ACTIVITY: a node reading its newest backup back, " +
		"once a day on each of them with nobody asking. What a person acts on is a " +
		"node whose backups stay untested, which a finding says",
	"node_changed": "AN AUDIT, NOT ACTIVITY: a node's release, a setting of its own " +
		"file or a harness's release that is not what it was. The feed reaches every " +
		"member, and what a node's file says is for whoever runs the deployment",
	"node_join_acted": "AN AUDIT, NOT ACTIVITY: who let which machine into the fleet, and " +
		"when it was given the company's keys, for whoever runs the deployment. What a machine " +
		"calls itself is nobody's word but its own, and the feed reaches every member",
	"fleet_settings_changed": "AN AUDIT, NOT ACTIVITY: how many copies the logs are kept " +
		"in and how long events are, for whoever runs the deployment, as what a node's " +
		"file says is",
	"object_store_given_up": "AN AUDIT, NOT ACTIVITY: a place that the company's files " +
		"were moved out of and that is gone for good, for whoever runs the deployment, " +
		"as a change of where they are is",
	"fleet_key_acted": "AN AUDIT, NOT ACTIVITY: another key that the whole deployment " +
		"encrypts under, for whoever runs it: nobody's work is any different for it",
	"code_mirror_pushed": "AN AUDIT, NOT ACTIVITY: what a repository's home " +
		"published to its push mirror, as often as once a minute for a busy " +
		"repository, which went where the repository's " +
		"settings told it to — nobody acts on one. The event log keeps it " +
		"for whoever asks what the company published and when; a push that " +
		"failed is code_mirror_failing's, never an event",
	"code_imported": "AN AUDIT, NOT ACTIVITY: where a repository's contents " +
		"came from — the source it was imported from, the chunks, refs and " +
		"bytes that landed, and why it ended short where it did — whose " +
		"asking is already in the feed as the person's operator_acted, or is " +
		"the company document's for a declared import. The repository's row " +
		"keeps only its latest import, so the event log keeps every one, for " +
		"whoever asks where a repository came from and when",
	"code_expunged": "AN AUDIT, NOT ACTIVITY: what an expunge's commit took " +
		"out of a repository — its objects and bytes, and until when the " +
		"store still holds them — by the maintainer's weekly housekeeping " +
		"or serving a person's purge, whose asking is already in the feed " +
		"as that person's operator_acted. The repository's detail keeps " +
		"only its latest expunge, so the event log keeps every one, for " +
		"whoever asks what left the repository and when",
	"auxiliary_spend": "ACCOUNTING, NOT ACTIVITY: a coalesced record of what " +
		"auxiliary calls cost for one key, beside the turns' own phases. In " +
		"the feed they would push the turns, failures and deliveries a " +
		"reader watches out of a ring that holds the whole company's last " +
		"few hundred events; their spend reaches every spend figure through " +
		"the rollups, and a turn's page reads them by its turn id",
	"code_fetched": "AN AUDIT, NOT ACTIVITY: one record per reader of a " +
		"`visibility: unit` repository's contents per fifteen-second flush, " +
		"and a busy company's readers — a CI token fetching on every build, " +
		"seats reading files a line range at a time — write them faster than " +
		"a person reads a feed, pushing the turns, failures and deliveries a " +
		"reader watches out of a ring that holds the whole company's last few " +
		"hundred events. Who read a repository is answered where it is asked: " +
		"Gitlet's readers route and `" + toolname.CodeRepoReaders + "`, summed across " +
		"the fleet from the usage domain these rows are derived into",
	"wake_held": "COUNTED, NOT WATCHED: one record per agent seat a change " +
		"told and did not wake, and every comment, chat post and page edit " +
		"that names or reaches a seat without asking it anything holds one, " +
		"faster than a person reads a feed, pushing the turns, failures and " +
		"deliveries a reader watches out of a ring that holds the whole " +
		"company's last few hundred events. A seat's held wakes are read " +
		"where they are asked, from the turn ledger these rows are counted " +
		"into",
	"own_record_marked": "BOOKKEEPING, NOT ACTIVITY: the runtime audit's record " +
		"of a call that kept the caller's own bookkeeping, a room's read " +
		"cursor, an inbox's read and snooze marks, their pins, which nobody " +
		"else's work reads. A person reading their rooms writes one a room, " +
		"and in the feed they pushed the turns, failures and deliveries a " +
		"reader watches out of a ring that holds the whole company's last few " +
		"hundred events, each worded as the tool that wrote it. The audit " +
		"keeps every one, read with every other runtime audit record",
	"code_check_finished": "COUNTED, NOT WATCHED: one record per attempt of a " +
		"check that ended (a second only as the correction of an ending its " +
		"row replaced, naming that ending), and every push of every change " +
		"ends each check its repository's checks file defines — a busy " +
		"company's faster than a person reads a feed, pushing the turns, " +
		"failures and deliveries a reader watches out of a ring that holds " +
		"the whole company's last few hundred events. An attempt's ending is " +
		"read where it is asked — the change's checks, the repository's — " +
		"from its row on the code log; these rows are what a node's day " +
		"counts",
}

// announced are the PERSISTED types whose row's write is announced, each with
// the reason: the data node that writes such a row publishes event_recorded
// naming it once it can be read (internal/observe's package doc says why the
// feed's own copy of the event cannot say so). A screen asks for such a record
// again as its word lands, where nothing else would move it.
var announced = map[string]string{
	"agent_turn_browser_held": "an open trace asks for its turn again as a person's hold of " +
		"its browser is recorded: no phase of the turn lands with it, the agent's launch " +
		"running on in its box",
}

// Announced reports whether the write of a persisted type's row is announced
// as event_recorded.
func Announced(eventType string) bool {
	_, ok := announced[eventType]
	return ok
}

// AnnouncedReasons returns every announced type with its reason.
func AnnouncedReasons() map[string]string { return maps.Clone(announced) }

// liveOnly is the subset of [excluded] that still drives the live projection.
//
// A subset rather than the same set: agent_turn_progress, the two seat
// lifecycle events and the budget snapshot move a live row without joining the
// activity feed, and event_recorded moves the screens reading the row it
// names, while raw_webhook reaches the projector not at all, because it is
// published onto the inbound notification topic rather than onto
// crewlet.events.* — the feed hears a delivery through inbound_delivery.
var liveOnly = map[string]bool{
	"agent_turn_progress": true,
	"agent_spawned":       true,
	"agent_terminated":    true,
	"budget_meters":       true,
	"seat_inbox_waiting":  true,
	"event_recorded":      true,
}

// Category names an event type's dashboard category and reports whether the
// type is placed at all. An unplaced type is neither persisted nor fed to the
// activity feed.
func Category(eventType string) (string, bool) {
	p, ok := categories[eventType]
	return p.category, ok
}

// RateAuthorOf reports who authors a categorised type's rate, and whether the
// type is placed at all.
//
// Only a PLACED type has one here: an excluded type is out of the estate
// whoever sets its pace, which is the point of excluding it.
func RateAuthorOf(eventType string) (RateAuthor, bool) {
	p, ok := categories[eventType]
	return p.rate, ok
}

// LiveOnly reports whether a type is excluded from the store while still
// driving the live projection.
func LiveOnly(eventType string) bool { return liveOnly[eventType] }

// KeptOutOfFeed reports whether a type is one of the [unfed]: persisted, and
// deliberately not a line of the activity feed.
//
// THE NARROWING, NOT THE ADMISSION. A reader holding a categorised envelope
// asks this and nothing else, so the category stays the one statement that a
// type is persisted — a type this build does not know, which a newer peer's
// stored row can be, is a feed row exactly as it was.
func KeptOutOfFeed(eventType string) bool {
	_, kept := unfed[eventType]
	return kept
}

// Unfed returns every persisted type the activity feed does not carry, sorted —
// for a reader of the store that rebuilds the feed and has to name them in a
// filter.
func Unfed() []string { return slices.Sorted(maps.Keys(unfed)) }

// UnfedReasons returns every unfed type with its reason.
func UnfedReasons() map[string]string { return maps.Clone(unfed) }

// Excluded reports why a type is kept out of the event store, or "" if it is
// not deliberately excluded — which, for a type with no category either, means
// nobody has placed it.
func Excluded(eventType string) string { return excluded[eventType].Reason }

// WebhookCategory is the category every inbound DELIVERY row is filed under,
// and the one inbound_delivery alone carries.
//
// Its rows are the one family whose type column is not the event's type: an
// inbound_delivery is filed under the delivery's own label
// (`webhook:desk`) with the provider's bytes as its payload — see
// internal/observe — because that is what an operator matches against
// their provider's console. Named rather than spelled in the map, since
// the integration counts (internal/api/queries) and the dashboard's delivery
// panels select on this value.
const WebhookCategory = "webhook"

// CategoryNames is every value the `category` column can hold, sorted.
//
// Exported so a docs generator and the guard test read the same list the
// engine files rows under, rather than a copy somebody has to remember to
// update.
func CategoryNames() []string {
	seen := map[string]bool{}
	for _, placed := range categories {
		seen[placed.category] = true
	}
	out := slices.Sorted(maps.Keys(seen))
	return out
}

// TypesByCategory groups every placed type under its category, each group
// sorted. The docs table is generated from this.
func TypesByCategory() map[string][]string {
	out := map[string][]string{}
	for eventType, placed := range categories {
		out[placed.category] = append(out[placed.category], eventType)
	}
	for _, group := range out {
		slices.Sort(group)
	}
	return out
}

// Exclusions returns every deliberately-excluded type with its cause and its
// reason.
func Exclusions() map[string]Exclusion {
	return maps.Clone(excluded)
}

// AdmissionViolations reports every way the node estate's admission rule is
// currently broken. AN EMPTY SLICE IS THE ONLY PASSING ANSWER.
//
// THE RULE: no event type whose rate an unauthenticated caller authors reaches
// the node estate. The estate is a local file on a disk an operator sized, and
// such a type hands its size, and the cost of every backup and snapshot, to
// whoever makes the requests. A failed login is the example: the per-attempt
// fact belongs on a metrics counter and only a COALESCED event, per source per
// minute from the engine's own loop, is a row.
//
// Reported, never a startup refusal or panic: a violation is a mistake in two
// tables here, caught by a test, not a condition a running node can reach.
func AdmissionViolations() []string {
	return admissionViolations(categories, excluded)
}

// admissionViolations is [AdmissionViolations] over tables it is HANDED, so
// the rule can be exercised against a taxonomy that breaks it. A guard that
// can only ever be run against a correct table proves nothing about what it
// would do with a wrong one.
func admissionViolations(placed map[string]placement, kept map[string]Exclusion) []string {
	var out []string
	for eventType, p := range placed {
		switch {
		case p.rate == RateAnonymous:
			out = append(out, eventType+" is categorised as "+p.category+
				" and its rate is authored by an unauthenticated caller: "+
				"exclude it with cause "+string(CauseAnonymousRate)+" and "+
				"categorise the coalesced event instead")
		case !p.rate.Valid():
			out = append(out, eventType+" is categorised as "+p.category+
				" and states no rate author: an unstated author is not a "+
				"claim that the rate is bounded")
		}
	}
	for eventType, why := range kept {
		if _, alsoPlaced := placed[eventType]; alsoPlaced {
			out = append(out, eventType+" is both categorised and excluded ("+
				string(why.Cause)+"): the category wins, so the exclusion "+
				"excludes nothing")
		}
	}
	slices.Sort(out)
	return out
}
