package types

import (
	"cmp"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events"
)

// A person's control over a running seat: pausing, resuming, a turn a pause
// stopped, a note sent a running turn, and a wake handed to one. A pause itself
// is a coordination record (coord.SeatPause); these are the fleet's account,
// published once by the writer whose compare-and-set won.
//
// # Who did it, in three halves
//
// Every `…_by` is the author iam.ActorFor names, beside its `…_by_kind`
// (iam.ActorKind) and the `operator_id` the gesture came through (`pat:<id>`,
// `session:<lineage>`, or the login). Tracker and page records carry the same
// three under the same names, so feed and history rows cannot name two people.

func init() {
	events.Register[SeatPaused]()
	events.Register[SeatResumed]()
	events.Register[AgentTurnStopped]()
	events.Register[AgentTurnSteered]()
	events.Register[AgentTurnJoined]()
	events.Register[SeatPlaced]()
	events.Register[SeatReleased]()
	events.Register[SessionPlansReset]()
	events.Register[SeatMemoryDeleted]()
}

// SeatMemoryDeleted records that a person deleted a file a seat's harness
// keeps between launches, one entry of it, or a text of it no run had merged:
// the seat's next launch, on any node, starts without it. Published once the executor log's record lands, by
// the node that wrote it.
type SeatMemoryDeleted struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`

	// Harness is the harness keeping it, Path the file's path in its home,
	// and Entry the entry's key in the file's format, empty where the whole
	// file went. The path and key are the harness's own words.
	Harness string `json:"harness"`
	Path    string `json:"path" untrusted:"name"`
	Entry   string `json:"entry,omitempty" untrusted:"name"`

	// Unmerged is the digest of the text no run had merged, where that alone
	// went and the file stands.
	Unmerged string `json:"unmerged,omitempty"`

	// By, ByKind and OperatorID are who deleted it — see the file's doc for
	// the three halves.
	By         string `json:"deleted_by"`
	ByKind     string `json:"deleted_by_kind"`
	OperatorID string `json:"operator_id,omitempty"`

	// Position is the executor log's record of it.
	Position string `json:"position"`

	// RecordsKept are the files still holding a deleted skill's record, which
	// the delete could not read or key, or could not read a skill file to tell
	// its name is not shared; the skill went all the same.
	RecordsKept []string `json:"records_kept,omitempty" untrusted:"name"`
}

// EventType is the "seat_memory_deleted" wire type.
func (SeatMemoryDeleted) EventType() string { return "seat_memory_deleted" }

// Role is the seat whose harness kept it.
func (e SeatMemoryDeleted) Role() string { return e.RoleName }

// AgentID is that seat's instance.
func (e SeatMemoryDeleted) AgentID() string { return e.Agent }

// SummaryFor names who deleted it.
func (e SeatMemoryDeleted) SummaryFor(actor string) string {
	what := "a file of its " + e.Harness + " memory"
	if e.Entry != "" {
		what = "an entry of its " + e.Harness + " memory"
	}
	if e.Unmerged != "" {
		what = "a text of its " + e.Harness + " memory not merged yet"
	}
	return lead(actor, "had "+what+" deleted by "+e.By)
}

// SessionPlansReset records that a person reset the plans and task lists a
// seat's conversation carries: every later launch continuing it, on any node,
// starts without them. Published once the executor log's record lands, by the
// node that wrote it.
type SessionPlansReset struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`

	// ConversationKey is the conversation reset, Turn the turn it was named
	// by: never `turn_id`, since the reset is no event of that turn's, and the
	// Turn screen draws every event carrying one as the turn's.
	ConversationKey string `json:"conversation_key"`
	Turn            string `json:"named_turn"`

	// By, ByKind and OperatorID are who reset it — see the file's doc for
	// the three halves.
	By         string `json:"reset_by"`
	ByKind     string `json:"reset_by_kind"`
	OperatorID string `json:"operator_id,omitempty"`

	// Position is the executor log's record of it.
	Position string `json:"position"`
}

// EventType is the "session_plans_reset" wire type.
func (SessionPlansReset) EventType() string { return "session_plans_reset" }

// Role is the seat whose conversation it is.
func (e SessionPlansReset) Role() string { return e.RoleName }

// AgentID is that seat's instance.
func (e SessionPlansReset) AgentID() string { return e.Agent }

// SummaryFor names who reset the plans.
func (e SessionPlansReset) SummaryFor(actor string) string {
	return lead(actor, "had a conversation's plans reset by "+e.By)
}

// SeatPaused records that a person paused a seat: it takes no new work until
// somebody resumes it, and its mail waits on its inbox meanwhile.
type SeatPaused struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`

	// PausedBy is who paused it, PausedByKind what sort of author that is,
	// and OperatorID the credential they did it through — see the file's
	// doc for the three halves.
	PausedBy     string `json:"paused_by"`
	PausedByKind string `json:"paused_by_kind"`
	OperatorID   string `json:"operator_id,omitempty"`

	// Reason is why, in the pauser's own words. Optional.
	Reason string `json:"reason,omitempty"`

	// StopRunning is whether the pause also asked the seat's running work
	// to stop rather than finish: the turn it was on ends at its next round,
	// and an executor it had launched — launching or running — is ended at
	// once, its box reclaimed ([ExecutorStopped]). Its effect, when a
	// turn was running or parked on such a run, is that turn's own
	// [AgentTurnStopped].
	StopRunning bool `json:"stop_running,omitempty"`

	// PausedAt is when the pause was taken — the record's own instant,
	// which a re-announced pause (one amended to stop the running turn)
	// keeps.
	PausedAt time.Time `json:"paused_at"`
}

// EventType is the "seat_paused" wire type.
func (SeatPaused) EventType() string { return "seat_paused" }

// Role is the paused seat.
func (e SeatPaused) Role() string { return e.RoleName }

// AgentID is the paused seat's instance.
func (e SeatPaused) AgentID() string { return e.Agent }

// SummaryFor names who paused the seat, which is the one question a feed row
// about a pause is asked.
func (e SeatPaused) SummaryFor(actor string) string {
	phrase := "was paused by " + e.PausedBy
	if e.StopRunning {
		phrase += ", stopping its turn"
	}
	return lead(actor, phrase)
}

// SeatResumed records that a person lifted a seat's pause, so it takes work
// again — the mail that waited first, in order.
type SeatResumed struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`

	// ResumedBy, ResumedByKind and OperatorID are who lifted it and the
	// credential they did it through, in the three halves of
	// [SeatPaused.PausedBy].
	ResumedBy     string `json:"resumed_by"`
	ResumedByKind string `json:"resumed_by_kind"`
	OperatorID    string `json:"operator_id,omitempty"`

	// PausedBy, PausedByKind and PausedAt are the pause this lifted, so the
	// row that ends a pause says how long it lasted and whose it was
	// without joining back to a row that may have aged out of the log.
	PausedBy     string    `json:"paused_by"`
	PausedByKind string    `json:"paused_by_kind"`
	PausedAt     time.Time `json:"paused_at"`
}

// EventType is the "seat_resumed" wire type.
func (SeatResumed) EventType() string { return "seat_resumed" }

// Role is the resumed seat.
func (e SeatResumed) Role() string { return e.RoleName }

// AgentID is the resumed seat's instance.
func (e SeatResumed) AgentID() string { return e.Agent }

// SummaryFor names who resumed the seat.
func (e SeatResumed) SummaryFor(actor string) string {
	return lead(actor, "was resumed by "+e.ResumedBy)
}

// AgentTurnStopped records that a turn was ended by a person rather than by
// itself: a pause that asked to stop the running turn reached that turn's next
// round, and the turn ended there — or ended the executor the turn was
// parked on, and the turn with it ([ExecutorStopped]).
//
// THE TRIGGER IS SPENT, not handed back: the dispatcher records it in the
// completion ledger, because a person who stopped a turn did not ask for it to
// be run again the moment they resume the seat. What the turn did before the
// stop is on its own phases; the turn's completion carries `stopped` rather
// than `failed`, and this row says who stopped it.
type AgentTurnStopped struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the turn was dispatched for — see
	// [AgentPhaseCompleted.WorkKey] and ADR-0017.
	WorkKey string `json:"work_key,omitempty"`

	// StoppedBy, StoppedByKind and OperatorID are who paused the seat with
	// the stop and the credential they did it through, in the three halves
	// of [SeatPaused.PausedBy], and Reason is what they gave.
	StoppedBy     string `json:"stopped_by"`
	StoppedByKind string `json:"stopped_by_kind"`
	OperatorID    string `json:"operator_id,omitempty"`
	Reason        string `json:"reason,omitempty" untrusted:"fence"`
}

// EventType is the "agent_turn_stopped" wire type.
func (AgentTurnStopped) EventType() string { return "agent_turn_stopped" }

// Role is the seat whose turn was stopped.
func (e AgentTurnStopped) Role() string { return e.RoleName }

// AgentID is the instance whose turn was stopped.
func (e AgentTurnStopped) AgentID() string { return e.Agent }

// SummaryFor names who stopped the turn.
func (e AgentTurnStopped) SummaryFor(actor string) string {
	return lead(actor, "had its turn stopped by "+e.StoppedBy)
}

// SteerOutcome is what became of a person's note to a running turn.
type SteerOutcome string

const (
	// SteerDelivered — the turn read the note, at the boundary its record
	// names ([SteerBoundary]): what "read" means differs by boundary, and
	// the boundary says which. A launch's brief that told the note again,
	// after a step that took it never handed it over, says so
	// ([AgentTurnSteered.Retold]).
	SteerDelivered SteerOutcome = "delivered"

	// SteerExpired — the turn ended before anything read the note. It is not
	// carried to a later turn: a note is an instruction about the work in
	// flight, and a later turn is other work. Never at a park: a turn parked
	// on its executor's question holds its notes for whatever resumes it.
	SteerExpired SteerOutcome = "expired"

	// SteerMissed is a note a step took for its reader, which never had it:
	// the take's answer was lost, so the record marks the read unanswered; or
	// a Claude Code hook served it and every serve was lost, each a hook's
	// serve its harness gave up or its job's whole session proves it never
	// took, one the latter. And no later step read it: a later launch whose
	// job started records it read by its brief, delivered there. Named at the
	// step that took it or the last serve, reported by the turn's ending.
	SteerMissed SteerOutcome = "missed"

	// SteerUnconfirmed is a note handed to its executor's harness, by a poll
	// (OpenCode's) or a hook's answer (Claude Code's), which never confirmed
	// it before the turn ended: OpenCode by its own confirmation, Claude Code
	// by its session's record, its harness having given up each call that
	// served it included, since an answer can outrun the cancel. Its session
	// may hold it. Named at the step it was handed over at.
	SteerUnconfirmed SteerOutcome = "unconfirmed"
)

// SteerOutcomes is every outcome this build records.
var SteerOutcomes = []SteerOutcome{SteerDelivered, SteerExpired, SteerMissed, SteerUnconfirmed}

// Valid reports whether an outcome off the wire is one this build knows.
func (o SteerOutcome) Valid() bool { return slices.Contains(SteerOutcomes, o) }

// SteerBoundary is where a delivered note was read: which kind of step of the
// turn put it in front of a model.
//
// FIVE, because a turn reads notes in two kinds of place and they mean
// different things. The engine's own loop reads a note at the opening of one of
// its runs ([SteerBoundaryRound]) and an executor in its brief
// ([SteerBoundaryBrief]): the engine sent it. Inside its run the harness reads
// it at a step of its own loop — Claude Code after a batch of tool calls
// ([SteerBoundaryToolBatch]) or as it was about to finish
// ([SteerBoundaryFinish]), each where the harness handed the note to its model;
// OpenCode at its next step ([SteerBoundaryStep]), once it reported putting the
// note in front of the model.
type SteerBoundary string

const (
	// SteerBoundaryRound — at the opening of a run of the engine's own loop
	// (the reviewer), at the round it starts.
	SteerBoundaryRound SteerBoundary = "round"

	// SteerBoundaryBrief — in the brief an executor was launched with.
	SteerBoundaryBrief SteerBoundary = "brief"

	// SteerBoundaryToolBatch — Claude Code, after a batch of tool calls, once
	// the job's session showed its hook took it.
	SteerBoundaryToolBatch SteerBoundary = "tool_batch"

	// SteerBoundaryFinish — Claude Code, as the run was about to finish, once
	// the job's session showed its hook took it.
	SteerBoundaryFinish SteerBoundary = "finish"

	// SteerBoundaryStep — OpenCode, at its next step.
	SteerBoundaryStep SteerBoundary = "step"
)

// SteerBoundaries is every boundary this build records.
var SteerBoundaries = []SteerBoundary{
	SteerBoundaryRound, SteerBoundaryBrief, SteerBoundaryToolBatch, SteerBoundaryFinish,
	SteerBoundaryStep,
}

// Valid reports whether a boundary off the wire is one this build knows.
func (b SteerBoundary) Valid() bool { return slices.Contains(SteerBoundaries, b) }

// AgentTurnSteered records what became of one person's note to a running turn
// (internal/agent/steer): read at a boundary, expired unread, missed by the
// step that took it, or never confirmed by an executor ([SteerOutcome]).
//
// PUBLISHED BY THE NODE WHOSE STEP READ THE NOTE, or BY THE NODE THAT FINISHED
// THE TURN'S ENDING for notes no step reported ([AgentTurnSteered.Retold]);
// never by the node that took the request, which cannot see the turn. Its other
// records die with the turn, so this row carries the note's text.
//
// ONE CONSTRUCTOR, internal/agent/steer's Record, builds every one; it lives
// with its publishers because a payload literal outside this package reads as
// one to internal/engine's TestEveryRegisteredEventTypeIsPublishedSomewhere.
type AgentTurnSteered struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the turn was dispatched for — see
	// [AgentPhaseCompleted.WorkKey] and ADR-0017.
	WorkKey string `json:"work_key,omitempty"`

	// NoteID is the note's identity, the person's request id: one request
	// is one note, however often it was retried.
	NoteID  string       `json:"note_id"`
	Outcome SteerOutcome `json:"outcome"`

	// Phase, Iteration and Round are where a DELIVERED note landed: the
	// phase and iteration that read it, and the round, on the phase's
	// one-based scale, whose provider call first saw it — round 1 for an
	// executor, whose record is one round of the engine's
	// ([AgentPhaseCompleted.Rounds]). For a MISSED note, the step that took
	// it; for an UNCONFIRMED one, the executor's job it was handed to, whose
	// iteration is absent where the record no longer names it. Absent on an
	// expired note, which nothing read.
	Phase     Phase `json:"phase,omitempty"`
	Iteration int   `json:"iteration,omitempty"`
	Round     int   `json:"round,omitempty"`

	// Boundary is the kind of step that read a delivered note
	// ([SteerBoundary]), and LaunchID the executor's launch that read it, set
	// for a brief and for every read inside a run so a reader puts the note on
	// the job whose record the read belongs to; and the same of the step that
	// took a missed note, or handed an unconfirmed one over. Both are absent
	// on an expired note, which nothing read, and LaunchID on a step of the
	// engine's own loop.
	Boundary SteerBoundary `json:"boundary,omitempty"`
	LaunchID string        `json:"launch_id,omitempty"`

	// Retold says a delivered note was read in a launch's brief that told it
	// again, after a step that took it never handed it over: that step's
	// take recorded it read and its answer was lost, and this brief is where
	// the executor was handed it. Reported by the turn's ending, as the run's
	// record knows it, where that brief's job started. Absent on every other
	// record.
	Retold bool `json:"retold,omitempty"`

	// Note is what the person wrote.
	Note string `json:"note"`

	// SteeredBy, SteeredByKind and OperatorID are who sent it and the
	// credential they sent it through, in the three halves of
	// [SeatPaused.PausedBy], and SentAt when the turn took it.
	SteeredBy     string    `json:"steered_by"`
	SteeredByKind string    `json:"steered_by_kind"`
	OperatorID    string    `json:"operator_id,omitempty"`
	SentAt        time.Time `json:"sent_at"`
}

// EventType is the "agent_turn_steered" wire type.
func (AgentTurnSteered) EventType() string { return "agent_turn_steered" }

// Role is the seat whose turn was steered.
func (e AgentTurnSteered) Role() string { return e.RoleName }

// AgentID is the instance whose turn was steered.
func (e AgentTurnSteered) AgentID() string { return e.Agent }

// SummaryFor names who sent the note and what became of it. An outcome this
// build does not know, a newer peer's, is said as no more than the note having
// been sent: claimed as read or as expired, it would say what nobody recorded.
func (e AgentTurnSteered) SummaryFor(actor string) string {
	switch e.Outcome {
	case SteerDelivered:
		return lead(actor, "read a note from "+e.SteeredBy)
	case SteerExpired:
		return lead(actor, "finished before reading a note from "+e.SteeredBy)
	case SteerMissed:
		return lead(actor, "missed a note from "+e.SteeredBy+", taken by a step that never handed it over")
	case SteerUnconfirmed:
		return lead(actor, "was handed a note from "+e.SteeredBy+" and never confirmed reading it")
	default:
		return lead(actor, "was sent a note from "+e.SteeredBy)
	}
}

// JoinOutcome is what became of a wake the engine handed a running turn's run
// as an item of its job (internal/sandbox's RunNote.Wake).
type JoinOutcome string

const (
	// JoinDelivered — a step of the run read the wake, or its next job's brief told
	// it (a meet's message no step read), so the turn worked it:
	// its delivery is recorded worked and starts no turn of its own.
	JoinDelivered JoinOutcome = "delivered"

	// JoinUnconfirmed — the wake was handed to the run's harness, which never
	// confirmed reading it, so its session may hold it. Its delivery stays on
	// the seat's inbox and runs as a turn of its own.
	JoinUnconfirmed JoinOutcome = "unconfirmed"

	// JoinUnread — nothing handed the wake to the run before its job ended. Its
	// delivery stays on the seat's inbox and runs as a turn of its own; a meet's
	// message has none left, and is unread only where its run had no next job.
	JoinUnread JoinOutcome = "unread"

	// JoinHandedBack — a step of the run read the wake and the run handed it
	// back to its writer (`hand_back_message`): its delivery runs as a turn of its
	// own, and the run owes it nothing. Recorded beside the wake's delivered
	// record, under an id of its own.
	//
	// OR THE RUN ENDED WITHOUT ANSWERING IT, which gives it back the same way
	// (internal/engine's giveBack).
	JoinHandedBack JoinOutcome = "handed_back"

	// JoinStopped — a step of the run read the wake, and its writer stopped the
	// run before it answered: the message ends with the stop and starts no turn.
	// Recorded as [JoinHandedBack] is.
	JoinStopped JoinOutcome = "stopped"
)

// JoinOutcomes is every outcome this build records.
var JoinOutcomes = []JoinOutcome{JoinDelivered, JoinUnconfirmed, JoinUnread, JoinHandedBack, JoinStopped}

// Valid reports whether an outcome off the wire is one this build knows.
func (o JoinOutcome) Valid() bool { return slices.Contains(JoinOutcomes, o) }

// AgentTurnJoined records what became of one wake handed to a running turn's
// run ([JoinOutcome]), once under one id: by the node whose read confirmed it,
// or by the node that ended its job (a relaunch, or the turn's ending). A wake
// read and then handed back or stopped has a second record, under an id of its
// own, so count wakes by WakeID. ONE CONSTRUCTOR, internal/agent/steer's Joined.
// It carries none of the message's words, which the conversation it was written
// in keeps.
type AgentTurnJoined struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	TurnID      string `json:"turn_id"`
	// WorkKey is the unit of work the turn was dispatched for — see
	// [AgentPhaseCompleted.WorkKey] and ADR-0017.
	WorkKey string `json:"work_key,omitempty"`

	// WakeID is the wake's identity as it was filed, and TriggerIDs the
	// deliveries on the seat's inbox it stands for.
	WakeID     string      `json:"wake_id"`
	TriggerIDs []string    `json:"trigger_ids,omitempty"`
	Outcome    JoinOutcome `json:"outcome"`

	// LaunchID is the job the wake was handed to, and Boundary and Iteration
	// the step that read a delivered one or served an unconfirmed one: where
	// no step is known Boundary is absent, which tells Iteration's 0 apart.
	LaunchID  string        `json:"launch_id"`
	Boundary  SteerBoundary `json:"boundary,omitempty"`
	Iteration int           `json:"iteration"`

	// WrittenBy and WrittenByKind are who wrote the message, WrittenOn the
	// surface it was written on, OwesAnswer whether it asked for an answer,
	// and SentAt when it was written.
	WrittenBy     string    `json:"written_by"`
	WrittenByKind string    `json:"written_by_kind,omitempty"`
	WrittenOn     string    `json:"written_on,omitempty"`
	OwesAnswer    bool      `json:"owes_answer"`
	SentAt        time.Time `json:"sent_at"`

	// Happened is the engine's sentence on what happened, where the wake is an
	// event ([NotificationEvent.Did]) and no message: WrittenBy is then who did
	// it, "" for nobody. "" for a message.
	Happened string `json:"happened,omitempty"`
}

// EventType is the "agent_turn_joined" wire type.
func (AgentTurnJoined) EventType() string { return "agent_turn_joined" }

// Role is the seat whose turn the wake joined.
func (e AgentTurnJoined) Role() string { return e.RoleName }

// AgentID is the instance whose turn the wake joined.
func (e AgentTurnJoined) AgentID() string { return e.Agent }

// SummaryFor names who wrote the message, or what happened and who did it, and
// what became of it, an outcome this build does not know said as no more than the
// wake having been handed over. A writer or an actor nobody named is left out.
func (e AgentTurnJoined) SummaryFor(actor string) string {
	what, about, tail := "a message", " about its work", ""
	switch {
	case e.Happened != "" && e.WrittenBy != "":
		what, about, tail = "what "+e.WrittenBy+" did", "", ": "+e.Happened
	case e.Happened != "":
		what, about, tail = "news", " of its work", ": "+e.Happened
	case e.WrittenBy != "":
		what += " from " + e.WrittenBy
	}
	switch e.Outcome {
	case JoinDelivered:
		return lead(actor, "read "+what+about+tail)
	case JoinUnconfirmed:
		return lead(actor, "was handed "+what+" and never confirmed reading it"+tail)
	case JoinUnread:
		return lead(actor, "ended its job before reading "+what+tail)
	case JoinHandedBack:
		return lead(actor, "handed "+what+" back to its own turn"+tail)
	case JoinStopped:
		by, answering := cmp.Or(e.WrittenBy, "somebody"), "answering their message"
		if e.Happened != "" {
			answering = "dealing with what they did"
		}
		return lead(actor, "was stopped by "+by+" before "+answering+tail)
	default:
		return lead(actor, "was handed "+what+tail)
	}
}

// SeatPlaced records that a node took a seat: it runs on OnNode from Since,
// the tenure's start on the lease store's clock, under Epoch, until a
// [SeatReleased] of the same epoch, or until a later epoch's tenure begins
// (the node stopped without saying so). With [SeatReleased] it is how long no
// node held the seat, which nothing else keeps.
type SeatPlaced struct {
	Agent       string    `json:"agent_id"`
	AgentHandle string    `json:"agent_handle"`
	RoleName    string    `json:"role"`
	OnNode      string    `json:"on_node"`
	Epoch       int64     `json:"epoch"`
	Since       time.Time `json:"since"`
}

// EventType is the "seat_placed" wire type.
func (SeatPlaced) EventType() string { return "seat_placed" }

// Role is the placed seat.
func (e SeatPlaced) Role() string { return e.RoleName }

// AgentID is the placed seat's instance.
func (e SeatPlaced) AgentID() string { return e.Agent }

// SummaryFor names the node the seat runs on.
func (e SeatPlaced) SummaryFor(actor string) string {
	return lead(actor, "now runs on "+e.OnNode)
}

// SeatReleased records that a node gave a seat up, or lost it: the tenure of
// Epoch on OnNode ended, for Reason (the seat host's release reason).
type SeatReleased struct {
	Agent       string `json:"agent_id"`
	AgentHandle string `json:"agent_handle"`
	RoleName    string `json:"role"`
	OnNode      string `json:"on_node"`
	Epoch       int64  `json:"epoch"`
	Reason      string `json:"reason"`
}

// EventType is the "seat_released" wire type.
func (SeatReleased) EventType() string { return "seat_released" }

// Role is the released seat.
func (e SeatReleased) Role() string { return e.RoleName }

// AgentID is the released seat's instance.
func (e SeatReleased) AgentID() string { return e.Agent }

// SummaryFor names the node that let the seat go, and why.
func (e SeatReleased) SummaryFor(actor string) string {
	return lead(actor, "stopped running on "+e.OnNode+": "+e.Reason)
}
