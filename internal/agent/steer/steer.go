// Package steer is how a person's note reaches a turn that is already running.
//
// A turn runs for minutes, and a person watching it sometimes sees it heading
// the wrong way — about to post to the wrong channel, re-reading the page it
// already has, missing the one constraint they forgot to write down. Stopping
// it throws away everything it has done; waiting for it to finish and filing a
// correction costs a whole second turn. A STEER is the third answer: a short
// note that enters the running work at its NEXT STEP, as something the model
// reads before it decides what to do next.
//
// # Where it lands, and why there
//
// Wherever the work's own loop pauses between steps with nothing half done.
// The turn's own conversation — the reviewer — is a run of the engine's loop,
// and a note lands at the OPENING of its next run, as a USER message after the
// seat fence: a note that arrives while a run is going ends that run as soon as
// the calls of the response it arrived during have their answers
// ([Box.Waiting] is how the tool loop asks), and the next run opens with it.
// The work itself is a harness's own run in a box, and the engine has no
// round there to open: a note reaches it in the BRIEF the run starts with, and
// inside the run at a boundary of the harness's own loop, through the run's tool
// bridge — where the harness places what a hook hands it (Claude Code, after a
// batch of tool calls or as it is about to finish), or as a message of its own
// at the next step (OpenCode). The two vendors place it differently, and the
// engine sends it either way at a point where every call has its answer, so a
// note never sits between a call and its result — which a provider rejects
// outright, and which would make a model read the note as the tool's output.
// The ENGINE never folds a note into a tool's result either, which any tool's
// output could imitate; where a harness then places a hook's context is the harness's
// own — Claude Code, on some models, appends it to the end of the batch's last
// tool result as a reminder of its own — so the run's standing instruction
// tells the model a note by the heading the harness puts on it and by the note's
// own, and never by where it sits (internal/sandbox/executor, steer.go).
// After the fence, because a turn this node no longer holds, or one a person
// stopped, must not be told anything more. And the ENGINE never edits a system
// prompt mid-turn: the system prompt is the frozen prefix a provider caches on,
// and moving it re-bills the whole prompt on every later request.
//
// # Two homes, one after the other
//
// Before a turn launches its executor, its notes wait in the [Box] the turn's
// first segment holds, on the node running it, reached by the signed scatter
// on the steer wire (wire.go). From the run's launch to the turn's end they wait
// on the run's own record in the coordination store, sealed, where any node may
// file one and the run, its reviewer and whatever resumes the turn take them
// from (internal/engine, runsteer.go, and ADR-0067). Every read is recorded on
// that record by the write that hands the note over, so the record's read notes
// are the turn's carried notes ([Read]), which open every later phase.
//
// The launch hands the box's notes over in the write that creates the record
// ([Box.HandOver]): they ride it waiting, ahead of any note filed there
// directly. A launch that fails before the write gives them back
// ([Box.Reopen]); one that fails after it leaves them to the record's ending.
// A read the record marks unanswered or restarted ([Reading].Unanswered,
// Restarted) is carried as read all the same, and no continuation of that job
// holds it until a launch has told it again (ToldSince).
//
// # Who may steer
//
// Decided on the turn's SEAT: its lead, or admin. A turn whose run is out names
// the seat on its record under a sealed anchor, which the asking node reads
// itself, with no scatter. Before that the asking node cannot know the seat:
// admin is admitted at once, a caller who leads nobody is refused at once, and
// anybody else's call first sends a [Request.Probe], which offers nothing (one
// nobody answers is `unavailable`), then is decided again on the seat it names
// before the note is offered.
//
// The reviewer and every phase of the engine's own loop read notes. A read
// note is carried into every
// later phase, or the reviewer would grade against the task the person
// corrected. So the source a runner reads ([runner.SteerSource]) is a box or the
// record, never both: two sources would read one note twice.
//
// # What this package is
//
// The [Box] one segment holds, the wire a note crosses to reach it, and the
// vocabulary of what became of a note — where it was read ([Reading]), and the
// record that says so ([Record]). A leaf: it knows nothing of the loop that
// drains it, the engine that serves it or who publishes the record, because
// each of those is a different package's answer and the vocabulary is the one
// thing they share.
//
// # Four answers, and a note is one note
//
// An offer is answered with a [Status], and the four are four different facts
// a person acts on differently: taken ([StatusAccepted]), the turn holds too
// many unread notes already ([StatusFull]), the turn has taken as many notes as
// a turn takes ([StatusSpent]), and the turn has ended ([StatusClosed]). A retry
// of a note already taken is answered [StatusAccepted] and adds nothing: the
// note's id is the person's request id, so a retry after an answer that was lost
// in transit is the same note, and a turn that read the same instruction twice
// would act on it twice. A note's id is the request's Idempotency-Key as
// internal/api/opkey scoped it to its principal, so an MCP call, which names
// none, is a new note every time. The node running the turn remembers the last
// 256 turns it ended, so a note that raced an end is answered closed rather than
// by silence, which the asker reads as `unknown`.
//
// # What counts as unread
//
// "Unread" on a run's record, for the five notes a turn may hold waiting
// ([MaxPendingNotes]), means waiting for a step to read it. A note a poll
// served its harness (OpenCode's), which has not yet confirmed putting it in
// front of its model at its next step, still counts. A note a hook's answer
// handed to the model at the step it answered (a live hook serve on the run's
// record, internal/sandbox's RunNote.LiveServe) does not, whatever its
// session's record later says, and counts again once its serve is lost.
//
// # Where a brief tells a note
//
// A brief tells the notes the turn has read in the order the record numbered
// their reads, never in the order its runner came to hold them. The reads a
// segment makes reach it before the record has numbered them (Order zero), so
// the source that recorded them says where they are ([Briefing].Orders, by
// id): every note the segment's source handed it from the record, and every
// note of the brief's own whose place the record holds already. That is one
// the record's word reads already, a lost take's, whose settle handed it to
// this brief, told at its take's place; and a waiting one a hook's serve
// placed (internal/sandbox's RunNote.Place), which the launch's write reads at
// that place, told at its first serve's. Neither is ever told after a note a
// later take read, a correction of it among them. A note of the brief's it
// places none of is read at the launch's own place, after every read; a
// source that keeps no record places nothing.
//
// # A wake handed to a running run is no note
//
// The engine may hand a running run somebody's message about its work, a
// [Wake], as an item of the run's job (internal/sandbox's RunNote.Wake): read
// between its steps as a note is, in its writer's fence and never as a
// person's correction, and reported as [types.AgentTurnJoined] ([Joined]).
// The review reads none, and nothing here holds one.
package steer

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
)

// MaxPendingNotes bounds the notes a turn holds unread.
//
// FIVE. A note is read at the turn's next step, which is seconds to a minute
// away; a person who has written five corrections into that window is having a
// conversation, and a conversation belongs in chat or on the work item, where
// it is threaded, kept and answered. The bound is also what keeps one step's
// reading from being a wall of notes the model weighs against its own task.
// A note a hook's live serve handed the model no longer counts as unread; one a
// poll served does until its harness confirms it ("What counts as unread").
const MaxPendingNotes = 5

// MaxTurnNotes bounds the notes one turn takes in all, read or not.
//
// TEN: two boxes' worth. A person who has sent one turn ten notes is having a
// conversation with it, which belongs on the work item for the reason five
// unread notes do. It also bounds the run's record, which every bridged call
// the run makes rewrites whole: a note's words are sealed as JSON whose encoder
// writes `<`, `>` and `&` as six bytes each, so a note of 2,000 of them seals to
// about 12.5 KiB with its sender and the seal's frame — the record holds every
// seal to 16 KiB (internal/sandbox's MaxNoteSealedBytes) — and the record writes
// the seal as base64, a third more: a turn's notes add at most ten of those
// bounds to it, about 213 KiB, and an ordinary note a few hundred bytes.
const MaxTurnNotes = 10

// MaxNoteRunes bounds one note.
//
// Two thousand runes — a paragraph. A steer re-points work in flight; an
// instruction longer than that is a brief, and a brief belongs on the work
// item where the turn and every later one can read it. Counted in runes
// because a person writes characters, not bytes.
const MaxNoteRunes = 2000

// Status is a box's answer to one offer, and a run record's to a note filed
// on it.
type Status string

const (
	// StatusAccepted — the turn holds the note and reads it at its next
	// step. Also the answer to a retry of a note already taken.
	StatusAccepted Status = "accepted"

	// StatusFull — the turn already holds [MaxPendingNotes] unread notes.
	// Nothing was taken; the same note may be sent again once the turn has
	// read what it holds.
	StatusFull Status = "full"

	// StatusSpent — the turn has already taken [MaxTurnNotes] notes, read or
	// not. Nothing was taken, and sending it again changes nothing: what is
	// left to say belongs on the work item.
	StatusSpent Status = "spent"

	// StatusClosed — the turn has ended, so nothing will read anything.
	StatusClosed Status = "closed"
)

// Statuses is every answer this build gives, in the order a reader's table
// lists them. An older peer reads one it does not know — [StatusSpent], to a
// build before it — as an answer it cannot act on, which its asker reports as
// `unknown`.
var Statuses = []Status{StatusAccepted, StatusFull, StatusSpent, StatusClosed}

// Valid reports whether a status off the wire is one this build knows. A newer
// peer may answer one it does not, and that must arrive as a value a caller
// can refuse to act on rather than as a decode error.
func (s Status) Valid() bool { return slices.Contains(Statuses, s) }

// Reads is when an accepted note will be read, as the person who sent it is
// told: what the turn is doing decides it.
type Reads string

const (
	// ReadsNextStep — the turn is working: its executor, or the engine's
	// own loop, reads the note at its next step.
	ReadsNextStep Reads = "next_step"

	// ReadsAfterAnswer — the turn's executor is parked on a question it
	// asked a person: the note waits, and whatever resumes the turn reads it
	// — the executor carried on with the answer, or the reviewer after it.
	ReadsAfterAnswer Reads = "after_answer"
)

// ReadsAll is every value of [Reads] this build answers.
var ReadsAll = []Reads{ReadsNextStep, ReadsAfterAnswer}

// Valid reports whether a value off the wire is one this build knows.
func (r Reads) Valid() bool { return slices.Contains(ReadsAll, r) }

// Note is one person's note to a running turn.
type Note struct {
	// ID is the note's identity, and it is the person's REQUEST id: a
	// retry of one request is one note. See the package doc.
	ID string

	// Text is the note, as the person wrote it.
	Text string

	// By, ByKind and OperatorID are who sent it, in the three halves
	// iam.ActorFor makes of a principal: the author (the seat for a person
	// the identity directory binds to one, the login for anybody else),
	// what sort of author that is, and the credential the note came
	// through. By is also the name the note is shown to the turn under —
	// the person where they are bound to a seat — so there is no second
	// "sender" name beside it to disagree with.
	By         string
	ByKind     iam.ActorKind
	OperatorID string

	// At is when the box took it, in UTC.
	At time.Time

	// SentBefore says the source handed the note over after a note filed
	// later that its reader already holds, so its reader is told it was sent
	// before that one (prompts.SteerMessageSentBefore), never that it is the
	// later word. Set by the source as it hands the note over, never filed.
	SentBefore bool
}

// Validate reports what is wrong with a note's text, or nil. The ONE rule,
// read by the tool that takes a note from a person and by the node that
// offers it to a box, so the two cannot disagree about what a note may be.
func Validate(text string) error {
	switch n := utf8.RuneCountInString(strings.TrimSpace(text)); {
	case n == 0:
		return errEmpty
	case n > MaxNoteRunes:
		return &TooLongError{Runes: n}
	}
	return nil
}

var errEmpty = validationError("a note has no text")

type validationError string

func (e validationError) Error() string { return string(e) }

// TooLongError is a note past [MaxNoteRunes].
type TooLongError struct{ Runes int }

func (e *TooLongError) Error() string {
	return "a note is " + strconv.Itoa(e.Runes) + " characters and may be at most " +
		strconv.Itoa(MaxNoteRunes)
}

// Reading is where a turn read a note: the phase, iteration and round, on the
// phase's own one-based scale, the kind of step ([types.SteerBoundary]) and, for
// an executor's read, the launch that read it; At is when.
type Reading struct {
	Phase     types.Phase
	Iteration int
	Round     int
	Boundary  types.SteerBoundary
	Launch    string
	At        time.Time

	// Order is the place of the write that recorded the read among the run's
	// record's reads (sandbox.NoteRead.Order) — what tells a read a saved
	// session accounts for from one made after it
	// (sandbox.SessionCapture.NoteCursor) — and zero for a read this segment
	// made, which the record places after every session its run was saved
	// with before the segment began.
	Order int

	// Unanswered says the record marks the read as one whose take's answer was
	// lost (sandbox.NoteRead.Unanswered): the executor's harness named by
	// Launch was never handed the note at that step, though the turn carries
	// it as read — so no session of that job holds it from there, and a launch
	// that continues one is told it again.
	Unanswered bool

	// Restarted says the record holds the read as a hook's serve its job's
	// session showed read, and a resume of that session is not known to hold
	// (sandbox.NoteRead.Restarted): so a launch that continues one tells it
	// again, as a note it may already show.
	Restarted bool

	// ToldSince is the first launch, by its place among the turn's, whose brief
	// told a restarted read again (sandbox.NoteRead.ToldSince), zero for none:
	// a session of that launch or a later one holds the note.
	ToldSince int64
}

// Briefing is what a launch's brief takes of a turn's notes: Notes, the ones it
// is the first to read, which the launch's write records read, and Unanswered,
// every note the turn has read whose read its record marks unanswered as the
// brief read them, by id (sandbox.NoteRead.Unanswered).
//
// The marks are read off the same record: a mark can land after the segment
// read the record it resumed from, so a launch counts them as they stand when
// it briefs. Orders is the place (Reading.Order) of every note the segment's
// source handed it from the record, and of every note of Notes whose place the
// record already holds, by id; nil from a source that keeps no record ("Where
// a brief tells a note").
type Briefing struct {
	Notes      []Note
	Unanswered []string
	Orders     map[string]int
}

// Read is a note the turn has read, and where: what a turn carries into every
// later phase.
type Read struct {
	Note
	Reading
}

// Turn is the turn a note was sent to, as its record names it.
type Turn struct {
	Agent, AgentHandle, Role, TurnID, WorkKey string
}

// End is what became of a note ([types.SteerOutcome]) and the step it came
// to: the step that read a delivered note, the one that took a missed note,
// the job an unconfirmed note was handed to. An expiry names none: nothing read
// the note.
//
// MADE BY Delivered, Retold, Missed, Unconfirmed and Expired ALONE, each with
// the step its outcome names or none, so no record can state an outcome without
// the step it came to, or an expiry that names one. The zero End is an expiry.
type End struct {
	outcome types.SteerOutcome
	at      *Reading
	// retold is a delivered note read in a brief that told it again
	// ([types.AgentTurnSteered.Retold]).
	retold bool
}

// Delivered is a note read where at says.
func Delivered(at Reading) End { return End{outcome: types.SteerDelivered, at: &at} }

// Retold is a note delivered in the launch's brief at says, which told it
// again after a step that took it never handed it over.
func Retold(at Reading) End { return End{outcome: types.SteerDelivered, at: &at, retold: true} }

// Missed is a note the step at says took for its reader, which never had it.
func Missed(at Reading) End { return End{outcome: types.SteerMissed, at: &at} }

// Unconfirmed is a note handed to the executor's job at says, which never
// confirmed reading it.
func Unconfirmed(at Reading) End { return End{outcome: types.SteerUnconfirmed, at: &at} }

// Expired is a note nothing read before the turn ended.
func Expired() End { return End{outcome: types.SteerExpired} }

// Record is the agent_turn_steered record of what became of note: end's
// outcome, at the step end names.
//
// THE ONE CONSTRUCTOR of the record, which every publisher calls — the runner,
// the bridge's run inbox and an ending — so no two of them build it differently:
// every outcome but an expiry says where, an expiry never names a step, the
// send time is always UTC, and the note is redacted ([redact.Secrets]): the
// run's record holds it sealed, and this record is read in the clear.
func Record(turn Turn, note Note, end End) types.AgentTurnSteered {
	ev := types.AgentTurnSteered{
		Agent: turn.Agent, AgentHandle: turn.AgentHandle, RoleName: turn.Role,
		TurnID: turn.TurnID, WorkKey: turn.WorkKey,
		NoteID: note.ID, Outcome: types.SteerExpired, Note: redact.Secrets(note.Text),
		SteeredBy: note.By, SteeredByKind: string(note.ByKind), OperatorID: note.OperatorID,
		SentAt: note.At,
	}
	if !ev.SentAt.IsZero() {
		ev.SentAt = ev.SentAt.UTC()
	}
	if end.at != nil {
		ev.Outcome = end.outcome
		ev.Phase, ev.Iteration, ev.Round = end.at.Phase, end.at.Iteration, end.at.Round
		ev.Boundary, ev.LaunchID = end.at.Boundary, end.at.Launch
		ev.Retold = end.retold
	}
	return ev
}

// MaxWakeRunes bounds the words a [Wake] carries. ONE THOUSAND: a wake is
// rendered whole beside a person's widest note in one Claude Code hook answer,
// in its writer's fence, and its conversation keeps whatever is past it, which
// the rendering names ([Wake.Cut]).
const MaxWakeRunes = 1000

// EarlierRun is a run of the seat's that read a message and ended without
// answering it: the facts whoever reads the message next is told, which judges
// them.
type EarlierRun struct {
	Turn      string               `json:"turn"`
	Outcome   executorkeep.Outcome `json:"outcome"`
	StoppedBy string               `json:"stopped_by" untrusted:"name"`

	// GaveTo is the turn of the seat's run it gave the message to as it ended
	// (submit_work's handed_over), "" for none: whose the message is while that
	// run is there and has not handed it back.
	GaveTo string `json:"gave_to"`
}

// Wake is somebody's message about a running turn's work, handed to the turn's
// run as an item of its job and opened from the engine's seal: who wrote it,
// where and for whom, whether it asks for an answer, its words, and the
// completion-ledger keys that mark its delivery on the seat's inbox worked once
// a step of the run reads it ([Joined]).
type Wake struct {
	// ID is the wake's identity as it was filed, and Triggers the ids of the
	// deliveries on the seat's inbox it stands for.
	ID       string
	Triggers []string

	// Keys are the completion-ledger keys that mark the deliveries worked: each
	// one's own, and a chat message's identity on its backend where it has one.
	Keys []string

	// By and ByKind are who wrote it, by seat handle or else login, and what
	// sort of writer that is, both empty for a writer neither names (one
	// outside the company is no agent); WorkingFor is whom it was written
	// for, as its delivery names that one (notify.WorkingForKey), "" for
	// nobody.
	By         string
	ByKind     iam.ActorKind
	WorkingFor string

	// Conversation and Partition are where it was written: its conversation's
	// identity and its thread's stamped partition key, never split by writer.
	Conversation, Partition string

	// Label is the fence its words are handed over in, decided as the turn's
	// own wake would decide it: the surface, the trust and the writers.
	Label provenance.Label

	// OwesAnswer says it asks for an answer, or, an event, for an act where it
	// happened, and At is when it was written.
	OwesAnswer bool
	At         time.Time

	// Owes is the delivery obligation its delivery would have put on a turn
	// of its own (turn.Reply's wire value), "" for none: what the turn whose
	// run reads it is held to as well. Seen is the log position of the record
	// it was derived from (notify.TriggerField), "" for one no position may
	// drop: what its conversation's seen-through mark is held to (ADR-0120).
	Owes, Seen string

	// Title is its item's title, and On the part of the item it was written on,
	// as its source names them, "" for none, each at most [MaxNameRunes] or
	// provenance.MaxPlaceRunes. NOT ITS WRITER'S WORDS, so never in Text.
	// Unplaced says it may be on one part, which its source does not name.
	Title    string `untrusted:"name"`
	On       string `untrusted:"name"`
	Unplaced bool

	// Text is its writer's words, at most [MaxWakeRunes] of them, and Cut how
	// many characters past those its message holds, which its conversation keeps.
	Text string `untrusted:"fence"`
	Cut  int

	// Emails is what it brings of its agent's emails, which the run that takes it
	// holds from its filing on: said to the record, so a wake read back has none.
	Emails executorkeep.EmailHeld

	// Relation is its writer's relation to the turn ([Relation]), and
	// OtherPin says it was written for the turn's requester under other
	// permissions than the run's, more or fewer.
	Relation Relation
	OtherPin bool

	// Name is its writer as its header names them: a seat by the chart's
	// label, a run by its key in the meet it said it in, a credential by its
	// login, an outside writer by the name their account shows, which they
	// chose. Platform and Account are an outside writer's: the header leads
	// with them, never with the name. A vendor may let its writer choose the
	// account too. Each at most [MaxNameRunes].
	Name     string `untrusted:"name"`
	Platform string
	Account  string `untrusted:"name"`

	// WritesFor is whom it was written for, as its delivery carried them,
	// the zero Principal for nobody carried; RunsFor whom the run works for,
	// whose permissions it holds.
	WritesFor, RunsFor Principal

	// Message is the chat message it was written as, whose receipt the engine
	// marks when a running turn takes it, as the engine names it; "" for a
	// wake whose message keeps no receipt.
	Message string

	// Given says the run's own seat gave it the message, judging it part of what
	// the run is doing where nothing it names says so (ADR-0169): the run is told,
	// and hands it back where it is not.
	Given bool

	// HandedOver says another run of the seat was to answer it, the last of
	// Earlier, and gave it to this one ([EarlierRun.GaveTo]): the run owes what it
	// asks as if it had been started for it.
	HandedOver bool

	// Brief is what the engine or a schedule of the company asks with it, for work
	// of the seat's no message brought: the words its own turn would open on, "" for
	// none. NOBODY ELSE'S WORDS, so outside the fence, and never cut: nothing else
	// keeps them.
	Brief string

	// HandedBack says the run handed it back to its writer
	// (`hand_back_message`), off its record in the clear: its delivery runs as
	// a turn of its own, so the run neither claims it nor owes its answer.
	HandedBack bool

	// Answered says the turn whose run read it delivered the answer it owes,
	// off its record in the clear (sandbox.SealedWake's): written with the
	// turn's end, so false on a run still to end.
	Answered bool

	// Earlier is the runs that read it before this one and ended without
	// answering it: the first and, where there were more, the last. Nil for
	// none.
	Earlier []EarlierRun

	// Meet and Seq are the meet it was said in and its place in the meet's one
	// order, "" and 0 for a wake from no meet, and MeetKind what it is there;
	// MeetSince is the number the meet had reached as the run joined it, on the
	// message it joined with ([types.MeetMessage.Since]), and MeetAwaits the outcome
	// the meet waited for the run's word on as it was sent.
	Meet       string
	Seq        int
	MeetKind   types.MeetMessageKind
	MeetSince  int
	MeetAwaits types.MeetAwaits

	// MeetNow is how that meet stands for the run as a brief tells w, read then and
	// never sealed: zero for a message a step is handed, whose meet is open.
	MeetNow MeetNow

	// Happened is what happened, where the wake is an event rather than a
	// message somebody wrote ([types.ExternalNotification.Happened]), nil for a
	// message. Text is then what the event carries of somebody's words, a
	// review's or an item's description, or "" for none.
	Happened *types.NotificationEvent
}

// MaxNameRunes bounds a wake's writer's name and account as filed
// ([Wake.Name], [Wake.Account]) and as its header shows them: a login's
// sixty-four and room, so a name its writer chose never crowds their words
// out of the item's bytes.
const MaxNameRunes = 128

// Relation is a wake's writer's relation to the turn its run works for,
// decided by the engine from identity alone, never by a model, the first that
// holds: the seat itself ([RelationSelf]), the engine ([RelationEngine]),
// another run of the seat ([RelationOwnRun]), its [RelationRequester], a
// [RelationLead] of the seat by the chart, a [RelationColleague] (any other
// seat, person or credential of the company), or [RelationOutside] the company.
// WHOEVER WRITES FOR SOMEBODY STANDS AS THEM ([Wake.WritesFor]), but under another
// pin as themselves ([Wake.OtherPin]).
type Relation string

const (
	// RelationSelf is the seat's own action, or its outcome: a record whose
	// actor is the seat, as one that reaches its own actor anyway does
	// (notify.WakesActor, a failed check of its own push).
	RelationSelf Relation = "self"
	// RelationEngine is a record the engine wrote as no actor (iam.ActorSystem):
	// never a person's or a colleague's.
	RelationEngine Relation = "engine"
	// RelationOwnRun is another run of the same seat, which said it in a meet
	// (types.MeetMessage.FromRunOf): one agent in two sessions, so neither a
	// record of its own nor a colleague's words.
	RelationOwnRun Relation = "own_run"
	// RelationRequester writes as whom the turn works for, under the run's
	// pin.
	RelationRequester Relation = "requester"
	// RelationLead writes as a seat the chart puts above the turn's seat; never an
	// administrator or a credential.
	RelationLead Relation = "lead"
	// RelationColleague is any other seat, person or credential.
	RelationColleague Relation = "colleague"
	// RelationOutside holds no seat, person or credential of the company.
	RelationOutside Relation = "outside"
)

// Relations is the closed set.
var Relations = []Relation{RelationSelf, RelationEngine, RelationOwnRun, RelationRequester, RelationLead,
	RelationColleague, RelationOutside}

// Valid reports whether r is one of [Relations].
func (r Relation) Valid() bool { return slices.Contains(Relations, r) }

// Said is r as the engine says it of a seat, person or credential, writer being how it
// names them: "" for a record of the seat's own or the engine's and another run of the
// seat, whom its reader names otherwise.
func (r Relation) Said(writer string) string {
	switch r {
	case RelationRequester:
		return writer + " is whom this turn works for."
	case RelationLead:
		return writer + " leads this seat, and is not whom this turn works for."
	case RelationColleague:
		return writer + " is a colleague, and not whom this turn works for."
	case RelationOutside:
		return writer + " is outside the company."
	}
	return ""
}

// Principal is somebody work is done for, as a wake's header names them: by
// identity ([types.ActsAsKind] and ID, a seat's handle, a credential's login or
// the email thread an outsider wrote in), a seat shown by the chart's label and a
// credential by its login. An outsider has no Name: a thread's id names nobody.
// The zero Principal names nobody.
type Principal struct {
	Kind types.ActsAsKind `json:"kind"`
	ID   string           `json:"id"`
	Name string           `json:"name"`
}

// MeetNow is how a meet stands for a run told one of its messages later
// ([Wake.MeetNow]).
type MeetNow string

const (
	// MeetOpen is a meet still open, the run in it.
	MeetOpen MeetNow = ""
	// MeetClosed is a meet closed since, or gone after its retention.
	MeetClosed MeetNow = "closed"
	// MeetLeft is an open meet the run is no longer in.
	MeetLeft MeetNow = "left"
	// MeetUnknown is a meet whose record could not be read.
	MeetUnknown MeetNow = "unknown"
)

// Valid reports whether n is a standing this build names.
func (n MeetNow) Valid() bool {
	return n == MeetOpen || n == MeetClosed || n == MeetLeft || n == MeetUnknown
}

// InAMeet reports whether w was said in a meet ([Wake.Meet]).
func (w Wake) InAMeet() bool { return w.Meet != "" }

// WritesForAnother reports whether w was written for somebody other than its
// writer ([Wake.WritesFor], [Wake.By]): BY IDENTITY, never by the names they
// are shown by, which a cut or a credential's login may make agree.
func (w Wake) WritesForAnother() bool { return w.WritesFor.Kind != "" && !w.writtenBy(w.WritesFor) }

// WriterIs is what w's writer is to its run THEMSELVES, where its relation is that of
// whom they wrote it for ([Wake.Relation]): the requester where the run works for them
// ([Wake.RunsFor]), by identity too, and a colleague where they wrote it for the
// requester or a lead under the run's pin.
func (w Wake) WriterIs() Relation {
	switch {
	case w.writtenBy(w.RunsFor):
		return RelationRequester
	case w.By == "" || w.OtherPin || !w.WritesForAnother():
		return w.Relation
	case w.Relation == RelationRequester, w.Relation == RelationLead:
		return RelationColleague
	}
	return w.Relation
}

// writtenBy reports whether p is w's writer.
func (w Wake) writtenBy(p Principal) bool {
	kind := types.ActsAsSeat
	if w.ByKind == iam.ActorOperator {
		kind = types.ActsAsCredential
	}
	return w.By != "" && p.Kind == kind && p.ID == w.By
}

// Joined is the agent_turn_joined record of what became of w, handed to job:
// outcome, at the step at names, nil where no step is known. THE ONE
// CONSTRUCTOR of the record, which every publisher calls, so the send time is
// always UTC and no record names a step its outcome came to none at.
func Joined(turn Turn, w Wake, job string, outcome types.JoinOutcome, at *Reading) types.AgentTurnJoined {
	ev := types.AgentTurnJoined{
		Agent: turn.Agent, AgentHandle: turn.AgentHandle, RoleName: turn.Role, TurnID: turn.TurnID,
		WorkKey: turn.WorkKey, WakeID: w.ID, TriggerIDs: slices.Clone(w.Triggers), Outcome: outcome,
		LaunchID: job, WrittenBy: w.By, WrittenByKind: string(w.ByKind), WrittenOn: string(w.Label.Source),
		OwesAnswer: w.OwesAnswer, SentAt: w.At,
	}
	if !ev.SentAt.IsZero() {
		ev.SentAt = ev.SentAt.UTC()
	}
	if w.Happened != nil {
		ev.Happened = w.Happened.Did
	}
	if at != nil && outcome != types.JoinUnread {
		ev.Boundary, ev.Iteration = at.Boundary, at.Iteration
	}
	return ev
}

// Box holds the notes offered to ONE turn segment and not yet read by it: the
// turn's first, until it launches its executor and hands what it still holds
// to the run's record ([Box.HandOver]).
//
// Safe for concurrent use: an offer arrives on a broker goroutine while the
// turn's loop drains on its own.
type Box struct {
	mu      sync.Mutex
	pending []Note
	seen    map[string]struct{}
	// taken is how many notes the box has ever taken — what [MaxTurnNotes]
	// bounds. Counted apart from seen, which a note with no id never joins.
	taken  int
	closed bool
	// handed is a box whose notes went to its turn's run record
	// ([Box.HandOver]): it takes no new note until [Box.Reopen].
	handed bool
	now    func() time.Time
}

// New opens a box.
func New() *Box { return &Box{seen: map[string]struct{}{}, now: time.Now} }

// Offer hands the box one note, and answers what became of it.
//
// A note whose id the box has taken before is answered [StatusAccepted] in
// every state — including after the box closed — and changes nothing. The
// first answer is the true one about that note: it was taken, and whether it
// was read or expired is recorded where the turn records it.
func (b *Box) Offer(n Note) Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, dup := b.seen[n.ID]; dup && n.ID != "" {
		return StatusAccepted
	}
	if status := b.statusLocked(); status != StatusAccepted {
		return status
	}
	if n.At.IsZero() {
		n.At = b.now().UTC()
	}
	b.pending = append(b.pending, n)
	b.taken++
	if n.ID != "" {
		b.seen[n.ID] = struct{}{}
	}
	return StatusAccepted
}

// statusLocked is what a new note is answered now. SPENT BEFORE FULL: a turn
// that has taken all it takes will never take this note, and a person told it
// is full would wait for a read that changes nothing.
func (b *Box) statusLocked() Status {
	switch {
	case b.closed || b.handed:
		return StatusClosed
	case b.taken >= MaxTurnNotes:
		return StatusSpent
	case len(b.pending) >= MaxPendingNotes:
		return StatusFull
	}
	return StatusAccepted
}

// Drain takes every note waiting, oldest first, and leaves the box empty.
//
// Nil on a closed box: a step that begins after the turn ended is not one the
// turn runs.
func (b *Box) Drain() []Note {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || len(b.pending) == 0 {
		return nil
	}
	out := b.pending
	b.pending = nil
	return out
}

// Take is [Box.Drain] as a round of the engine's loop reads it — where it is
// read is the caller's to record, and a box has nothing to write it on.
func (b *Box) Take(_ context.Context, _ Reading) []Note { return b.Drain() }

// Brief is [Box.Drain] as an executor's brief reads it: the notes the launch
// takes, which are the box's no longer — see [Box.Return] for a launch that
// fails. A box holds no read a take recorded, so it says none is unanswered.
func (b *Box) Brief(context.Context) Briefing { return Briefing{Notes: b.Drain()} }

// Return puts back notes a step took and could not deliver — a launch that
// failed before it wrote its run's record — AT THE FRONT, in their order, so
// they are read first by whatever reads next, or reported expired when the box
// closes. Dedupe is kept: a note taken once is still one note, and a retry of
// it is still answered accepted. A closed box keeps nothing.
func (b *Box) Return(_ context.Context, notes []Note) {
	if b == nil || len(notes) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.pending = append(slices.Clone(notes), b.pending...)
}

// HandOver ends the box's intake and answers every note it holds unread, for the
// caller to file where the turn's notes wait from here — its executor's
// record, in the write the launch makes to create it. A new note is answered
// closed from here, which tells its caller to look where the turn's notes went.
//
// Undone by [Box.Reopen] where that write never landed. Idempotent, and nothing
// on a closed box.
func (b *Box) HandOver() []Note {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.handed {
		return nil
	}
	b.handed = true
	out := b.pending
	b.pending = nil
	return out
}

// Reopen undoes a [Box.HandOver] whose notes reached no record — the launch
// failed before the write that would have created it: the box takes notes
// again, with notes, what the hand-over answered, back at the FRONT and in
// their order, so whatever reads the box next reads them first. A closed box
// keeps nothing and answers them, for the caller to report as the close would
// have.
func (b *Box) Reopen(notes []Note) []Note {
	if b == nil {
		return notes
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return notes
	}
	b.handed = false
	b.pending = append(slices.Clone(notes), b.pending...)
	return nil
}

// Waiting reports a note waiting to be read, without taking it — what ends a
// run of the engine's loop once its calls in flight are answered, so the next
// run reads the note as a user message rather than the harness reading it inside a
// tool's result.
func (b *Box) Waiting() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.closed && len(b.pending) > 0
}

// Close ends the box and returns the notes it took and nobody read — the ones
// that EXPIRED, because the segment ended before anything read them.
//
// Idempotent: a second close returns nothing, so a caller that closes on two
// paths reports each expired note once.
func (b *Box) Close() []Note {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	out := b.pending
	b.pending = nil
	return out
}

// Status is what [Box.Offer] would answer a NEW note now, without offering
// one — the answer a probe gives ([Request.Probe]). A note whose id the box
// has already taken is still answered accepted by an offer; a probe carries
// no id, so it is answered for a note the box has never seen.
func (b *Box) Status() Status {
	if b == nil {
		return StatusClosed
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.statusLocked()
}
