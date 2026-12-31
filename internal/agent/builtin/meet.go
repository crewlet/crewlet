package builtin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/colleague"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
	"github.com/crewlet/crewlet/internal/words"
)

// The tools an executor's run meets colleagues live with (docs/concepts/meets.md):
// `call_meet` and the six a run uses inside a meet, offered on the run's
// surface of its own, as the tools for the runs around it are. Each acts
// through the engine's [MeetDesk], which decides every refusal on the meet's
// record; the tools check their arguments, word the answer, and fence what a
// member said as its seat's words (ADR-0040, [memberLabel]) and a person as theirs. How
// a person speaks in one is steermeet.go's.

// The tools' wire names, each declared once in internal/toolname.
const (
	CallMeetTool          = toolname.CallMeet
	SpeakInMeetTool       = toolname.SpeakInMeet
	WaitInMeetTool        = toolname.WaitInMeet
	LeaveMeetTool         = toolname.LeaveMeet
	CloseMeetTool         = toolname.CloseMeet
	AnswerMeetOutcomeTool = toolname.AnswerMeetOutcome
	ReadMeetTool          = toolname.ReadMeet
)

// InMeetTools is the six tools a run uses inside a meet, offered on every
// launch whose node holds a desk: a run is joined in a meet a colleague calls
// at its next step, and its offer cannot grow after launch.
func InMeetTools() []string {
	return []string{SpeakInMeetTool, WaitInMeetTool, LeaveMeetTool, CloseMeetTool, AnswerMeetOutcomeTool,
		ReadMeetTool}
}

// MeetToolNames is all seven, [CallMeetTool] first, in [NewMeetTools]' order.
func MeetToolNames() []string { return append([]string{CallMeetTool}, InMeetTools()...) }

// MeetDesk is the engine's side of a meet (internal/engine's meetDesk).
// Declared here, by the consumer. Every method acts for turn's run and the
// job its bridge named; a [*MeetRefused] is the engine's refusal, any other
// error a node that could not decide.
type MeetDesk interface {
	// Call calls a meet: every colleague answered by its return. A meet that started
	// is [MeetCalled.Meet]; uuid.Nil is a call some needed seat could not
	// join, which started nothing and kept nothing.
	Call(ctx context.Context, turn *turnctx.Turn, job string, call MeetCall) (MeetCalled, error)

	// Speak sends one message to the meet.
	Speak(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, said MeetSaid) (MeetSpoken, error)

	// Wait waits up to bound for the meet's next message, or parks the run on
	// it.
	Wait(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, park bool,
		bound time.Duration) (MeetHeard, error)

	// Leave takes the caller's seat out of the meet, why being its words.
	Leave(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, why string) (MeetGone, error)

	// PutOutcome puts outcome to everyone in the meet, by which the caller is done
	// with it.
	PutOutcome(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, outcome string) (MeetEnding, error)

	// SayDone says that the caller is done with the outcome standing in the meet, and
	// SayMissing that it is not, missing being its message to everyone.
	SayDone(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID) (MeetEnding, error)
	SayMissing(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, missing string) (MeetEnding, error)

	// CloseNow closes the meet on the outcome standing in it, whoever is not done.
	CloseNow(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID) (MeetEnding, error)

	// Read is the meet as its event rows hold it, the messages past after.
	// It needs the run alone: a seat called to a meet reads it from any run.
	Read(ctx context.Context, turn *turnctx.Turn, id uuid.UUID, after int) (MeetRead, error)
}

// MeetCall is a call's arguments. Who calls, for whom it works, its work and
// its depth are the turn's, never the call's.
type MeetCall struct {
	Colleagues []MeetColleague
	// Runs is the runs of the caller's own seat it calls, each by turn id.
	Runs    []MeetRun
	Summary string
	Message string
	// AsksAnswer is whether the first message asks the colleagues for an
	// answer, as a message's does ([MeetSaid]).
	AsksAnswer bool
}

// MeetColleague is one colleague called, whether the caller needs them, and the turn of
// the session of theirs the meet is about, as `list_runs` shows it, "" for the caller's
// own work.
type MeetColleague struct {
	Seat    string
	Session string
	Needed  bool
}

// MeetRun is one run of the caller's own seat called, by its turn id as
// `list_runs` shows it, and whether the caller needs it.
type MeetRun struct {
	Turn   string
	Needed bool
}

// MeetCalled is a call's answer: the meet it started, uuid.Nil where it
// started none, and every seat's answer. Closed is a meet nobody else could be
// reached for, over before the call answered. Unheard is the members in it who may
// not have got the first message, by key.
type MeetCalled struct {
	Meet    uuid.UUID
	Seats   []MeetSeat
	Closed  bool
	Unheard []string
}

// MeetSeat is one member of a meet as the engine answers it, by its key: a
// seat's handle, or `<seat>/<turn id>` for a run of the caller's seat, which
// is always in it as a run ([meet.HowRun]). In the meet ([meet.StateJoined],
// or [meet.StateCalled] while a turn starts for it, How saying which), or out
// of it with its Reason. On is the item a colleague's session is on where a call's
// answer finds that it is not the caller's. Done is one that is done with the outcome
// put to it.
type MeetSeat struct {
	Seat   string      `json:"seat"`
	Needed bool        `json:"needed"`
	State  meet.State  `json:"state"`
	How    meet.How    `json:"how,omitempty"`
	On     string      `json:"on,omitempty"`
	Reason meet.Reason `json:"reason,omitempty"`
	Done   bool        `json:"done,omitempty"`
}

// MeetSaid is one message: To empty is everyone.
type MeetSaid struct {
	Text       string
	To         []string
	AsksAnswer bool
}

// MeetSpoken is what a message came to: its number, the members it went to,
// those called and still to join, told of it as they do, those out of the meet
// with why, and the people it names, who read it on the meet's page; Crewlet's
// closing word where the message was the meet's last; and the outcome the meet
// waits for the speaker's word on. Whether a member's run takes it
// is decided later, on that member's node: one that cannot comes back to the speaker
// as the engine's message in the meet.
type MeetSpoken struct {
	Seq     int
	To      []string
	Called  []string
	Absent  []MeetAbsent
	People  []string
	Closing *MeetMessage
	Awaits  types.MeetAwaits
}

// MeetAbsent is a member a message did not go to, being out of the meet, and
// why: never one still to join ([MeetSpoken.Called]).
type MeetAbsent struct {
	Seat   string      `json:"seat"`
	Reason meet.Reason `json:"reason"`
}

// MeetHeard is what a call in a meet hears back: the messages, how a wait for them
// ended ("" for a call that waited for none), and how a meet still open stands: the
// number of the message that puts its outcome, 0 for none, and whether it waits for
// the caller's own word on it; and, where nothing was heard, every other member in it and
// the people it asked who have not answered.
type MeetHeard struct {
	Messages []MeetMessage
	Ended    MeetWaitEnd
	Outcome  int
	Awaits   types.MeetAwaits
	Others   []MeetOther
	Asked    []MeetAsked
}

// MeetAsked is a person a message asked for an answer who has not spoken since: their
// name in the meet and that message's number. Late is one the meet waits for no longer
// ([meet.AnswerWait]).
type MeetAsked struct {
	Name string
	Seq  int
	Late bool
}

// MeetOther is another member still in a meet, by its key, as the caller is told of
// it: whether it is done with the outcome put to the meet, whether it was asked
// something it has not answered, and what its run is doing.
type MeetOther struct {
	Seat  string
	Done  bool
	Owes  bool
	Doing MeetDoing
}

// MeetDoing is what another member's run is doing, so that a wait on it is a choice
// and never a guess.
type MeetDoing string

const (
	// MeetDoingWork is a run at work: a message reaches it at its next step.
	MeetDoingWork MeetDoing = "work"
	// MeetDoingStart is a run on its way: a turn starts for the member, or goes on.
	MeetDoingStart MeetDoing = "start"
	// MeetDoingWaitHere is a run waiting for this meet's next message.
	MeetDoingWaitHere MeetDoing = "wait_here"
	// MeetDoingWaitPerson is a run waiting for a person's answer, which a message in the
	// meet carries on all the same: unasked, it says nothing there.
	MeetDoingWaitPerson MeetDoing = "wait_person"
	// MeetDoingWaitElsewhere is a run no message in the meet carries on: it waits for a
	// person to approve a call, for another run or in another meet.
	MeetDoingWaitElsewhere MeetDoing = "wait_elsewhere"
	// MeetDoingEnded is a run that is over, its member on its way out of the meet.
	MeetDoingEnded MeetDoing = "ended"
	// MeetDoingUnknown is a run this node could not read.
	MeetDoingUnknown MeetDoing = "unknown"
)

// meetDoingSaid is what each doing is said as, after a member's key.
var meetDoingSaid = map[MeetDoing]string{
	MeetDoingWork:          "at work",
	MeetDoingStart:         "its run is starting",
	MeetDoingWaitHere:      "waiting in this meet",
	MeetDoingWaitPerson:    "waiting for a person's answer, and still reached by a message here",
	MeetDoingWaitElsewhere: "waiting for something outside this meet",
	MeetDoingEnded:         "its run has ended",
	MeetDoingUnknown:       "what it is doing could not be read",
}

// Valid reports whether d is one this build says.
func (d MeetDoing) Valid() bool { return meetDoingSaid[d] != "" }

// MeetWaitEnd is how a wait ended.
type MeetWaitEnd string

const (
	// MeetHeardMessages is a wait that heard the meet's next messages.
	MeetHeardMessages MeetWaitEnd = "heard"
	// MeetHeardOtherMail is a wait ended early by other mail for the run.
	MeetHeardOtherMail MeetWaitEnd = "other_mail"
	// MeetHeardNothing is a wait that reached its bound with nothing heard.
	MeetHeardNothing MeetWaitEnd = "no_message_yet"
	// MeetHeardParked is a run parked on the meet: its job ends.
	MeetHeardParked MeetWaitEnd = "parked"
)

// MeetWaitEnds is the closed set.
var MeetWaitEnds = []MeetWaitEnd{MeetHeardMessages, MeetHeardOtherMail, MeetHeardNothing, MeetHeardParked}

// Valid reports whether e is one of [MeetWaitEnds].
func (e MeetWaitEnd) Valid() bool { return slices.Contains(MeetWaitEnds, e) }

// MeetMessage is one message of a meet. From empty is Crewlet's own word: a
// seat that left or could not take a message, or a close. FromKind is set where a person
// wrote it, whom From then names ([types.MeetMessage]), and Relation, where a wait
// heard it, is what its writer is to the run that did.
type MeetMessage struct {
	Seq        int                   `json:"seq"`
	From       string                `json:"from,omitempty"`
	FromKind   iam.ActorKind         `json:"from_kind,omitempty"`
	Relation   steer.Relation        `json:"-"`
	To         []string              `json:"to,omitempty"`
	Kind       types.MeetMessageKind `json:"kind,omitempty"`
	Text       string                `json:"text" untrusted:"fence"`
	AsksAnswer bool                  `json:"asks_answer,omitempty"`
	At         time.Time             `json:"at,omitzero"`
}

// MeetEnding is what a call toward a meet's end came to ([MeetDesk.PutOutcome],
// [MeetDesk.SayDone], [MeetDesk.SayMissing], [MeetDesk.CloseNow]): the number of the
// message it said, 0 for none, and what it hears back, Crewlet's closing word where
// the meet is over.
//
// HELD is a call that changed nothing: something was said to the caller in the meet
// that its run had not been handed, so it was made without that. Each message holds
// up one call. What it hears back is then what came of waiting a moment for it, and
// After the last message the run had been handed, which a read of the meet starts past.
type MeetEnding struct {
	Seq   int
	Heard MeetHeard
	Held  bool
	After int
}

// MeetGone is what a leave came to: the members who may not have got its reason,
// and Crewlet's closing word where that reason was the meet's last message.
type MeetGone struct {
	Unheard []string
	Closing *MeetMessage
}

// MeetRead is a meet as `read_meet` answers it, from its event rows: what it
// was for, who was in it and is done with its outcome, its messages in order, and the
// number of the one that puts that outcome, 0 for none. Incomplete, where set, says
// why some of it may be missing, so a message not read is never taken for one never
// said.
type MeetRead struct {
	Meet         string           `json:"meet_id"`
	Summary      string           `json:"summary" untrusted:"name"`
	CalledBy     string           `json:"called_by"`
	OpenedAt     time.Time        `json:"opened_at,omitzero"`
	ClosedAt     time.Time        `json:"closed_at,omitzero"`
	ClosedBy     string           `json:"closed_by,omitempty"`
	CloseReason  meet.CloseReason `json:"close_reason,omitempty"`
	Outcome      int              `json:"outcome_seq,omitempty"`
	Participants []MeetSeat       `json:"participants"`
	Messages     []MeetMessage    `json:"messages"`
	Incomplete   string           `json:"incomplete,omitempty"`
}

// ErrMeetUnheard is a read that found nothing of a meet while a node keeping
// the company's history did not answer: the meet may be in that node's part,
// so the read fails rather than call it unknown.
var ErrMeetUnheard = errors.New("builtin: a node that keeps the company's history did not answer, " +
	"and none that did holds the meet")

// MeetRefusal is why the engine refused a meet call.
type MeetRefusal string

const (
	// MeetRefusedUnknown is a meet id no meet has.
	MeetRefusedUnknown MeetRefusal = "unknown_meet"
	// MeetRefusedNotIn is a meet the caller's seat or run is not in.
	MeetRefusedNotIn MeetRefusal = "not_in_meet"
	// MeetRefusedLeft is a meet the caller's seat left, or was recorded out of.
	MeetRefusedLeft MeetRefusal = "left"
	// MeetRefusedClosed is a closed meet: no message, wait, leave or close.
	MeetRefusedClosed MeetRefusal = "closed"
	// MeetRefusedNoOutcome is an answer to an outcome nobody has put, or a close on it.
	MeetRefusedNoOutcome MeetRefusal = "no_outcome"
	// MeetRefusedOutcomeStands is an outcome put over another member's.
	MeetRefusedOutcomeStands MeetRefusal = "outcome_stands"
	// MeetRefusedBudget is a message past the meet's budget.
	MeetRefusedBudget MeetRefusal = "budget"
	// MeetRefusedEveryoneWaits is a wait that would leave every member waiting.
	MeetRefusedEveryoneWaits MeetRefusal = "everyone_waits"
	// MeetRefusedAwaited is a wait of the member its meet waits for.
	MeetRefusedAwaited MeetRefusal = "awaited"
	// MeetRefusedMeetsFull is a call from a run in as many meets as a run may
	// be.
	MeetRefusedMeetsFull MeetRefusal = "meets_full"
	// MeetRefusedCallerDone is a caller whose own job is no longer running.
	MeetRefusedCallerDone MeetRefusal = "caller_done"
	// MeetRefusedApart is a word of a run to which an outsider's words came
	// after it joined, in a meet whose own work has none.
	MeetRefusedApart MeetRefusal = "apart"
	// MeetRefusedInvalid is an argument the record does not take: `to` naming
	// a seat not in the meet.
	MeetRefusedInvalid MeetRefusal = "invalid"
)

// MeetRefusals is the closed set.
var MeetRefusals = []MeetRefusal{MeetRefusedUnknown, MeetRefusedNotIn, MeetRefusedLeft, MeetRefusedClosed,
	MeetRefusedNoOutcome, MeetRefusedOutcomeStands, MeetRefusedBudget, MeetRefusedEveryoneWaits, MeetRefusedAwaited,
	MeetRefusedMeetsFull, MeetRefusedCallerDone, MeetRefusedApart, MeetRefusedInvalid}

// Valid reports whether r is one of [MeetRefusals].
func (r MeetRefusal) Valid() bool { return slices.Contains(MeetRefusals, r) }

// class is the refusal class a model and a person's surface read r as.
func (r MeetRefusal) class() tools.Refusal {
	switch r {
	case MeetRefusedUnknown:
		return tools.RefusalNotFound
	case MeetRefusedNotIn, MeetRefusedApart:
		return tools.RefusalForbidden
	case MeetRefusedLeft, MeetRefusedCallerDone:
		return tools.RefusalNotRunning
	case MeetRefusedClosed, MeetRefusedOutcomeStands, MeetRefusedEveryoneWaits, MeetRefusedAwaited,
		MeetRefusedMeetsFull:
		return tools.RefusalConflict
	case MeetRefusedNoOutcome:
		return tools.RefusalNotReady
	case MeetRefusedBudget:
		return tools.RefusalNotesSpent
	}
	return tools.RefusalInvalid
}

// MeetRefused is a meet call the engine refused: why, and the sentence the
// run is told, which names the rule or the bound.
type MeetRefused struct {
	Reason MeetRefusal
	Said   string
}

func (e *MeetRefused) Error() string {
	return "builtin: meet refused (" + string(e.Reason) + "): " + e.Said
}

// NewMeetTools is the seven tools over desk with their annotations, nil
// without one. Every call but `read_meet` and `wait_in_meet` changes what
// colleagues are told, so each acts outside the turn (OpenWorld); none
// delivers, since an outcome reaches the work only when its writer posts it.
func NewMeetTools(desk MeetDesk) []tools.Entry {
	if desk == nil {
		return nil
	}
	acts := tools.Annotations{ReadOnly: mcp.No, Destructive: mcp.No, OpenWorld: mcp.Yes}
	entry := func(tool tools.Callable, a tools.Annotations) tools.Entry {
		return tools.Entry{Tool: tool, Origin: tools.OriginBuiltin, Annotations: a}
	}
	return []tools.Entry{
		entry(&callMeet{desk: desk}, acts),
		entry(&speakInMeet{desk: desk}, acts),
		entry(&waitInMeet{desk: desk}, tools.Annotations{ReadOnly: mcp.Yes}),
		entry(&leaveMeet{desk: desk}, acts),
		entry(&closeMeet{desk: desk}, acts),
		entry(&answerMeetOutcome{desk: desk}, acts),
		entry(&readMeet{desk: desk}, tools.Annotations{ReadOnly: mcp.Yes, Idempotent: mcp.Yes}),
	}
}

// meetRun is the job a meet call is made in, and the refusal of one made
// outside a seat's executor run ([runCall]): a meet's members are seats.
func meetRun(ctx context.Context, turn *turnctx.Turn, tool string) (job string, refusal *tools.Result) {
	if _, job, refusal = runCall(ctx, turn, tool); refusal == nil && turn.Seat == nil {
		r := refusedBy(tools.RefusalUnavailable, waitless(), tool+" is unavailable here: it acts for a "+
			"seat's executor in its box, and this call was not made by one.")
		return "", &r
	}
	return job, refusal
}

// meetRefusal is err as the model is told it: the engine's refusal in its own
// words, else the node's failure to decide.
func meetRefusal(ctx context.Context, tool string, err error, fact string) tools.Result {
	if refused, ok := errors.AsType[*MeetRefused](err); ok {
		return refusedBy(refused.Reason.class(), err, refused.Said)
	}
	return nodeFailure(ctx, tool, err, tool+" could not reach the meet", fact)
}

// meetArg is the meet id argument, or its refusal.
func meetArg(args map[string]any, tool string) (uuid.UUID, *tools.Result) {
	id, err := uuid.Parse(strings.TrimSpace(argString(args, "meet_id")))
	if err != nil {
		r := failedArg("meet_id", tool+" needs `meet_id`, the meet's id as the call that started it answered.")
		return uuid.Nil, &r
	}
	return id, nil
}

// wordsArg is a required argument of at most max characters, never cut: a
// colleague reads all of what is sent or nothing.
func wordsArg(args map[string]any, key, tool, what string, most int) (string, *tools.Result) {
	text := strings.TrimSpace(argString(args, key))
	switch n := utf8.RuneCountInString(text); {
	case text == "" || !utf8.ValidString(text):
		r := failedArg(key, fmt.Sprintf("%s needs `%s`, %s, in UTF-8.", tool, key, what))
		return "", &r
	case n > most:
		r := failedArg(key, fmt.Sprintf("%s: `%s` is %d characters, past the %d it carries. Nothing was "+
			"sent: say it in fewer words.", tool, key, n, most))
		return "", &r
	}
	return text, nil
}

// lineArg is an argument of one line of at most [meet.MaxSummaryRunes]
// characters, "" where optional and absent.
func lineArg(args map[string]any, key, tool, what string, optional bool) (string, *tools.Result) {
	if optional && strings.TrimSpace(argString(args, key)) == "" {
		return "", nil
	}
	text, refusal := wordsArg(args, key, tool, what, meet.MaxSummaryRunes)
	if refusal == nil && strings.ContainsAny(text, "\r\n") {
		r := failedArg(key, fmt.Sprintf("%s: `%s` is one line: %s.", tool, key, what))
		return "", &r
	}
	return text, refusal
}

// meetDescriptionBound is a wait's bound as a description says it.
func meetDescriptionBound() string { return statelog.Spoken(waitCallBound) }

// ---- call_meet --------------------------------------------------------- //

// callMeet is `call_meet`: colleagues called, each answered in the call.
type callMeet struct{ desk MeetDesk }

var (
	_ tools.SeatCallable   = (*callMeet)(nil)
	_ tools.DescribedAmong = (*callMeet)(nil)
)

func (t *callMeet) Name() string { return CallMeetTool }

func (t *callMeet) Description() string { return t.DescriptionAmong(nil) }

// DescriptionAmong names the colleague lookup only to a run offered it.
func (t *callMeet) DescriptionAmong(offered []string) string {
	return fmt.Sprintf("Call a meet: talk with AI colleagues live, each in their own session, without ending your "+
		"turn. Name up to %d by exact handle%s, or runs of your own seat by turn id%s, and send your first "+
		"message. If one you need cannot join, nothing starts, and the answer says what to do instead. People "+
		"are not called: ask them on the work. Then talk with `%s`.", meet.MaxColleagues,
		ifOffered(offered, LookupColleagueTool, " (from `"+LookupColleagueTool+"`)"),
		ifOffered(offered, ListRunsTool, " (from `"+ListRunsTool+"`)"), SpeakInMeetTool)
}

func (t *callMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"colleagues": map[string]any{
				"type": "array", "maxItems": meet.MaxColleagues,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"handle": map[string]any{"type": "string"},
						"turn_id": map[string]any{"type": "string", "description": "Which of their sessions the " +
							"meet is about, where that is not your own work: as `" + ListRunsTool + "` with their " +
							"`handle` shows it. They join as that session, with all it knows."},
						"needed": map[string]any{"type": "boolean", "description": "Default true: nothing " +
							"starts unless they can join."},
					},
					"required": []any{"handle"},
				},
			},
			"runs": map[string]any{
				"type": "array", "maxItems": meet.MaxColleagues,
				"description": "Other runs of your own seat, by the turn id `" + ListRunsTool +
					"` shows: each joins as it runs, never started.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"turn_id": map[string]any{"type": "string"},
						"needed":  map[string]any{"type": "boolean", "description": "As a colleague's."},
					},
					"required": []any{"turn_id"},
				},
			},
			"summary": map[string]any{"type": "string", "description": fmt.Sprintf("One line, at most %d "+
				"characters.", meet.MaxSummaryRunes)},
			"message": map[string]any{"type": "string", "description": fmt.Sprintf("At most %d characters: "+
				"what you need from them, with the context they lack.", steer.MaxWakeRunes)},
			"asks_answer": map[string]any{"type": "boolean", "description": "Default true: you need " +
				"their answer."},
		},
		"required": []any{"summary", "message"},
	}
}

func (t *callMeet) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *callMeet) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	job, refusal := meetRun(ctx, turn, CallMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	colleagues, refusal := colleaguesArg(turn, args)
	if refusal != nil {
		return *refusal, nil
	}
	runs, refusal := meetRunsArg(turn, args, len(colleagues))
	if refusal != nil {
		return *refusal, nil
	}
	summary, refusal := lineArg(args, "summary", CallMeetTool, "what the meet is for", false)
	if refusal != nil {
		return *refusal, nil
	}
	message, refusal := wordsArg(args, "message", CallMeetTool, "your first message", steer.MaxWakeRunes)
	if refusal != nil {
		return *refusal, nil
	}
	asks := true
	if v, ok := argval.Bool(args["asks_answer"]); ok {
		asks = v
	}
	called, err := t.desk.Call(ctx, turn, job, MeetCall{Colleagues: colleagues, Runs: runs, Summary: summary,
		Message: message, AsksAnswer: asks})
	if err != nil {
		return meetRefusal(ctx, CallMeetTool, err, ""), nil
	}
	if called.Meet == uuid.Nil {
		return refused(tools.RefusalNotReady, "Nothing started, and nothing waits: "+seatsSaid(called.Seats, true)+
			" "+MeetFallback), nil
	}
	if called.Closed {
		return refused(tools.RefusalNotReady, "Nobody could be reached, so the meet is closed: "+seatsSaid(called.Seats, false)+" Now "+meetWrite), nil
	}
	return jsonAnswer(meetCalledAnswer{Meet: called.Meet.String(), Seats: called.Seats,
		Next: calledNext(ctx, called)}, "")
}

// MeetFallback is what a call some needed seat could not join tells its
// caller to do instead: said here, when it matters, and nowhere in the
// executor's contract (internal/agent/prompts' meet section).
const MeetFallback = "Either meet those who can, and afterwards post the outcome where the work lives for " +
	"whoever missed it, with what is still needed from them; or " + meetWrite

// meetWrite is the way on without a meet.
const meetWrite = "write your question where you would without a meet (the work item, the change, the page, or " +
	"chat where it belongs to none)."

// meetCalledAnswer is a started meet's answer.
type meetCalledAnswer struct {
	Meet  string     `json:"meet_id"`
	Seats []MeetSeat `json:"seats"`
	Next  string     `json:"next"`
}

// calledNext is what a run that started a meet does next.
func calledNext(ctx context.Context, called MeetCalled) string {
	next := "The meet has started: " + seatsSaid(called.Seats, false)
	if len(called.Unheard) > 0 {
		next += " " + strings.Join(called.Unheard, ", ") + " may not have got your message" + ifOffers(ctx,
			SpeakInMeetTool, ": say it again to them alone, with `to`") + "."
	}
	next += ifOffers(ctx, SpeakInMeetTool, " Talk with `"+SpeakInMeetTool+"`, with `wait` to hear the "+
		"answer in the same call.")
	if slices.ContainsFunc(called.Seats, func(s MeetSeat) bool { return !inMeet(s) }) {
		next += " Whoever cannot join misses it: once it ends, post its outcome where the work lives for " +
			"them, with what is still needed from them."
	}
	return next
}

// inMeet reports whether s is in the meet, or a turn is starting for it.
func inMeet(s MeetSeat) bool { return s.State == meet.StateJoined || s.State == meet.StateCalled }

// seatsSaid is every seat's answer, one clause each: the seats that cannot
// join first where the call started nothing.
func seatsSaid(seats []MeetSeat, refused bool) string {
	var out []string
	for _, s := range seats {
		switch {
		case s.State == meet.StateJoined && s.How == meet.HowRun && strings.Contains(s.Seat, "/"):
			out = append(out, "your run "+s.Seat+couldOr(refused, " could join", " joined"))
		case s.State == meet.StateJoined && s.How == meet.HowRun:
			out = append(out, s.Seat+couldOr(refused, " could join", " joined")+" in its run on "+
				cmp.Or(s.On, "this work"))
		case inMeet(s):
			session := ""
			if s.On != "" {
				session = ", in its session on " + s.On
			}
			out = append(out, s.Seat+couldOr(refused, " had room for", " has")+" a run starting for the meet"+session)
		default:
			need := ""
			if s.Needed {
				need = ", whom you need,"
			}
			out = append(out, s.Seat+need+" cannot join: "+ReasonSaid(s.Reason))
		}
	}
	return strings.Join(out, "; ") + "."
}

func couldOr(refused bool, could, did string) string {
	if refused {
		return could
	}
	return did
}

// colleaguesArg is the colleagues argument resolved against the turn's chart,
// or its refusal: no more than [meet.MaxColleagues], each an agent's seat
// other than the caller's, named once, with the session of theirs the meet is about
// where one is named, which is the engine's to find. None is a call of runs alone
// ([meetRunsArg]).
func colleaguesArg(turn *turnctx.Turn, args map[string]any) ([]MeetColleague, *tools.Result) {
	list, _ := argval.List(args["colleagues"])
	if len(list) > meet.MaxColleagues {
		r := failedArg("colleagues", fmt.Sprintf("%s names at most %d `colleagues` and `runs` together.",
			CallMeetTool, meet.MaxColleagues))
		return nil, &r
	}
	self := turn.Seat.Handle()
	var out []MeetColleague
	for _, item := range list {
		fields, _ := argval.Object(item)
		target := strings.TrimSpace(argString(fields, "handle"))
		if target == "" {
			r := failedArg("colleagues", CallMeetTool+": each colleague needs its `handle`.")
			return nil, &r
		}
		seat, refusal := resolveSeat(turn, nil, target)
		if refusal != nil {
			return nil, refusal
		}
		switch {
		case seat.Kind == string(org.KindHuman):
			r := failedArg("colleagues", fmt.Sprintf("%s (%s) is a person, and people are not called: ask "+
				"them on the work, as you would without a meet. Nothing started.", seat.Name, seat.Handle))
			return nil, &r
		case seat.Handle == self:
			r := failedArg("colleagues", CallMeetTool+" calls colleagues, and "+seat.Handle+" is your own seat: "+
				"to meet its other runs, name them in `runs` by the turn ids `"+ListRunsTool+"` shows.")
			return nil, &r
		case slices.ContainsFunc(out, func(c MeetColleague) bool { return c.Seat == seat.Handle }):
			r := failedArg("colleagues", CallMeetTool+" names "+seat.Handle+" twice: name each colleague once.")
			return nil, &r
		}
		session := ""
		if named := strings.TrimSpace(argString(fields, "turn_id")); named != "" {
			id, err := uuid.Parse(named)
			if err != nil {
				r := failedArg("colleagues", CallMeetTool+": "+seat.Handle+"'s `turn_id` is none: name one of "+
					"their sessions as `"+ListRunsTool+"` with their `handle` shows it, or leave it out for a meet "+
					"about your own work.")
				return nil, &r
			}
			session = id.String()
		}
		needed := true
		if v, ok := argval.Bool(fields["needed"]); ok {
			needed = v
		}
		out = append(out, MeetColleague{Seat: seat.Handle, Session: session, Needed: needed})
	}
	return out, nil
}

// meetRunsArg is the runs argument, or its refusal: other runs of the caller's
// seat by turn id, each once, never the calling run, with the colleagues
// already named (colleagues of them) at least one and at most
// [meet.MaxColleagues] together. Whether each is a live run of the caller's
// seat is the engine's to decide, from its row.
func meetRunsArg(turn *turnctx.Turn, args map[string]any, colleagues int) ([]MeetRun, *tools.Result) {
	list, _ := argval.List(args["runs"])
	switch n := colleagues + len(list); {
	case n == 0:
		r := failedArg("colleagues", fmt.Sprintf("%s needs someone to meet: `colleagues` by handle, `runs` of "+
			"your own seat by turn id, or both, %d at most together.", CallMeetTool, meet.MaxColleagues))
		return nil, &r
	case n > meet.MaxColleagues:
		r := failedArg("runs", fmt.Sprintf("%s names at most %d `colleagues` and `runs` together; %d were named.",
			CallMeetTool, meet.MaxColleagues, n))
		return nil, &r
	}
	var out []MeetRun
	for _, item := range list {
		fields, _ := argval.Object(item)
		parsed, err := uuid.Parse(strings.TrimSpace(argString(fields, "turn_id")))
		id := parsed.String() // canonical, as the engine mints a turn id, in whatever form it came
		switch {
		case err != nil:
			r := failedArg("runs", CallMeetTool+": each run needs its `turn_id`, as `"+ListRunsTool+"` shows it.")
			return nil, &r
		case turn != nil && id == turn.RunID:
			r := failedArg("runs", CallMeetTool+": "+id+" is this run, already in the meet it calls: name "+
				"the other runs of your seat.")
			return nil, &r
		case slices.ContainsFunc(out, func(r MeetRun) bool { return r.Turn == id }):
			r := failedArg("runs", CallMeetTool+" names run "+id+" twice: name each run once.")
			return nil, &r
		}
		needed := true
		if v, ok := argval.Bool(fields["needed"]); ok {
			needed = v
		}
		out = append(out, MeetRun{Turn: id, Needed: needed})
	}
	return out, nil
}

// resolveSeat turns a model's spelling into a real seat of the turn's chart,
// or explains why not: a spelling that names nobody, or several, is the
// argument's fault; a turn with no organization in scope is this node's.
// env resolves the chart's `${VAR}` contacts ([Deps.Env]).
func resolveSeat(turn *turnctx.Turn, env org.EnvLookup, target string) (colleague.Seat, *tools.Result) {
	if turn.Org == nil {
		return colleague.Seat{}, refusalOf(refusedBy(tools.RefusalUnavailable, waitless(),
			"No organization is in scope, so there is nobody to ask."))
	}
	found := colleague.Resolve(target, Corpus(turn.Org, env, turn.WithholdsContacts))
	switch len(found) {
	case 0:
		return colleague.Seat{}, refusalOf(failed(fmt.Sprintf(
			"No colleague matches %q. Call "+LookupColleagueTool+" to find the right handle.",
			clip(target))))
	case 1:
		return found[0].Seat, nil
	}
	// EVERY candidate: the wanted handle is as likely to sort past a cap,
	// leaving the model to choose among options that exclude it.
	var names []string
	for _, c := range found {
		names = append(names, c.Seat.Handle)
	}
	return colleague.Seat{}, refusalOf(failed(fmt.Sprintf(
		"%q is ambiguous — it could be %s. Ask again with one exact handle.",
		clip(target), strings.Join(names, ", "))))
}

// ---- speak_in_meet ----------------------------------------------------- //

// speakInMeet is `speak_in_meet`: one message, and optionally the wait for
// the next, in one call.
type speakInMeet struct{ desk MeetDesk }

var _ tools.SeatCallable = (*speakInMeet)(nil)

func (t *speakInMeet) Name() string { return SpeakInMeetTool }

func (t *speakInMeet) Description() string {
	return fmt.Sprintf("Send a message to a meet you are in, to everyone or to members by key: a handle, "+
		"or `seat/turn id` for a run. It is never cut: say it in one go. Set `asks_answer` when you need an "+
		"answer, and `wait` to wait in this call for the meet's next message, up to %s, so a question and its "+
		"answer cost no ended turn. A meet carries a budget of messages; the one that spends it closes the "+
		"meet.", meetDescriptionBound())
}

func (t *speakInMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"text": map[string]any{"type": "string",
				"description": fmt.Sprintf("Your message, at most %d characters.", steer.MaxWakeRunes)},
			"to": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "Keys, or a person who spoke in it; everyone when absent."},
			"asks_answer": map[string]any{"type": "boolean"},
			"wait":        map[string]any{"type": "boolean"},
		},
		"required": []any{"meet_id", "text"},
	}
}

func (t *speakInMeet) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *speakInMeet) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	job, refusal := meetRun(ctx, turn, SpeakInMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	id, refusal := meetArg(args, SpeakInMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	text, refusal := wordsArg(args, "text", SpeakInMeetTool, "the message", steer.MaxWakeRunes)
	if refusal != nil {
		return *refusal, nil
	}
	var to []string
	for _, handle := range argStrings(args, "to") {
		if handle = strings.TrimSpace(handle); handle != "" && !slices.Contains(to, handle) {
			to = append(to, handle)
		}
	}
	asks := argBool(args, "asks_answer")
	if asks && personAmong(turn, to) {
		if refusal = nobodyAskedInWords(SpeakInMeetTool, "asks_answer", turn); refusal != nil {
			return *refusal, nil
		}
	}
	spoken, err := t.desk.Speak(ctx, turn, job, id, MeetSaid{Text: text, To: to, AsksAnswer: asks})
	if err != nil {
		return meetRefusal(ctx, SpeakInMeetTool, err, saidMaybe(ctx)), nil
	}
	answer := meetAnswer{Meet: id.String(), Sent: spoken.Seq, To: spoken.To, Called: spoken.Called,
		Absent: spoken.Absent}
	said := "Your message is sent." + calledSaid(spoken.Called) + peopleSaid(spoken.People)
	switch {
	case spoken.Closing != nil:
		answer.heard(ctx, MeetHeard{Messages: []MeetMessage{*spoken.Closing}})
	case argBool(args, "wait"):
		return answer.waited(ctx, turn, t.desk, job, id, SpeakInMeetTool, said)
	default:
		answer.Next = said + " An answer reaches you as a note at your next step" +
			ifOffers(ctx, WaitInMeetTool, ", or now with `"+WaitInMeetTool+"`") + "." + awaitsSaid(spoken.Awaits)
	}
	return answer.render(ctx, turn, SpeakInMeetTool)
}

// personAmong reports whether to, the keys a message is for, names somebody the chart does
// not name an agent: a person who spoke in the meet ([MeetDesk.Speak]). Never of one for
// everyone, which asks the meet's members, and those are agents.
func personAmong(turn *turnctx.Turn, to []string) bool {
	kindOf := kindIn(turn.Org)
	return slices.ContainsFunc(to, func(key string) bool {
		seat, _, _ := strings.Cut(key, "/")
		return kindOf(seat) != iam.ActorAgent
	})
}

// waited answers a with what a wait in meet id then hears, said being what the call
// did before it, which a wait that never started leaves to say.
func (a meetAnswer) waited(ctx context.Context, turn *turnctx.Turn, desk MeetDesk, job string, id uuid.UUID,
	tool, said string) (tools.Result, error) {

	heard, err := desk.Wait(ctx, turn, job, id, false, waitCallBound)
	if err != nil {
		a.Next = said + " The wait after it did not start: " + meetRefusal(ctx, tool, err, "").Output
		return a.render(ctx, turn, tool)
	}
	a.heard(ctx, heard)
	return a.render(ctx, turn, tool)
}

// meetIDParam is the schema of every tool's `meet_id`.
func meetIDParam() map[string]any {
	return map[string]any{"type": "string"}
}

// meetAnswer is what every tool used inside a meet but `read_meet` answers: the
// message sent, whom it went to, who is still to join and who is out of the meet,
// what was heard, and what to do next.
type meetAnswer struct {
	Meet     string        `json:"meet_id"`
	Sent     int           `json:"sent,omitempty"`
	To       []string      `json:"to,omitempty"`
	Called   []string      `json:"called,omitempty"`
	Absent   []MeetAbsent  `json:"absent,omitempty"`
	Ended    MeetWaitEnd   `json:"wait,omitempty"`
	Messages []MeetMessage `json:"messages,omitempty"`
	Next     string        `json:"next"`
}

// heard records what a call heard in a, with its next step.
func (a *meetAnswer) heard(ctx context.Context, heard MeetHeard) {
	a.Ended, a.Messages = heard.Ended, heard.Messages
	again := ifOffers(ctx, WaitInMeetTool, " with `"+WaitInMeetTool+"`")
	switch {
	case heard.Ended == MeetHeardOtherMail:
		a.Next = "Other mail reached your run: it reaches you at your next step. Read it, then wait again" + again +
			" if you still need the meet's answer."
	case heard.Ended == MeetHeardParked:
		a.Next = "Your run is parked on the meet. END YOUR TURN NOW: do not call `" + toolname.SubmitWork +
			"`. The meet's next message, or the answer to a question of yours, arrives as your next prompt, in this " +
			"session."
	case len(heard.Messages) > 0:
		a.Next = heardNext(ctx, heard)
	case heard.Ended == "":
		a.Next = "The meet goes on." + OthersSaid(heard) + " Go on with your work: what is said to you in it, and " +
			"its end, reach you as notes at your next step" + ifOffers(ctx, WaitInMeetTool, "; or wait for them "+
			"with `"+WaitInMeetTool+"`") + "." + awaitsSaid(heard.Awaits)
	default:
		a.Next = "No message yet." + OthersSaid(heard) + " Wait again" + again + ", park with `park`, or go on " +
			"with your work: a message reaches you as a note at your next step." + withoutThem(ctx, heard) +
			awaitsSaid(heard.Awaits)
	}
}

// OthersSaid says of the others in an open meet what each is doing and what the meet
// still waits for from them: their word on the outcome put to it, or, with none, an
// answer they were asked for; then of the people asked ([AskedSaid]). "" where heard
// names nobody.
func OthersSaid(heard MeetHeard) string { return membersDoing(heard) + AskedSaid(heard) }

// AskedSaid says which person has not answered what a message asked them, and what to do
// about one who is late: "" where heard names none.
func AskedSaid(heard MeetHeard) string {
	var said string
	for _, a := range heard.Asked {
		said += fmt.Sprintf(" No answer yet from %s, a person, to message %d", a.Name, a.Seq)
		if a.Late {
			said += ": the meet waits for them no longer. Go on without it: say in the outcome what is still " +
				"open, and ask it where the work lives"
		}
		said += "."
	}
	return said
}

// membersDoing is [OthersSaid] of the members.
func membersDoing(heard MeetHeard) string {
	var waited, rest []MeetOther
	for _, o := range heard.Others {
		if o.Owes && heard.Outcome == 0 || !o.Done && heard.Outcome > 0 {
			waited = append(waited, o)
		} else {
			rest = append(rest, o)
		}
	}
	doing := func(of []MeetOther) string {
		said := make([]words.Said, len(of))
		for i, o := range of {
			said[i] = words.Said(o.Seat + " (" + meetDoingSaid[o.Doing] + ")")
		}
		return words.And(said)
	}
	done := func() string {
		keys := make([]string, len(rest))
		for i, o := range rest {
			keys[i] = o.Seat
		}
		return membersSaid(keys)
	}
	outcome := fmt.Sprintf("the outcome in message %d", heard.Outcome)
	switch {
	case len(heard.Others) == 0:
		return ""
	case heard.Outcome > 0 && len(waited) == 0:
		return " Everyone else in it is done with " + outcome + ": " + done() + "."
	case heard.Outcome > 0 && len(rest) == 0:
		return " Nobody else in it is done with " + outcome + " yet: " + doing(waited) + "."
	case heard.Outcome > 0:
		return " Done with " + outcome + ": " + done() + ". Not done yet: " + doing(waited) + "."
	case len(waited) == 0:
		return " Also in it: " + doing(rest) + "."
	case len(rest) == 0:
		return " Asked and not answered yet: " + doing(waited) + "."
	}
	return " Asked and not answered yet: " + doing(waited) + ". Also in it: " + doing(rest) + "."
}

// withoutThem is how a meet is closed on its outcome while others in it are not done,
// "" for a caller who is not done itself, or with no outcome to close it on.
func withoutThem(ctx context.Context, heard MeetHeard) string {
	if heard.Outcome == 0 || heard.Awaits.Seq > 0 {
		return ""
	}
	return ifOffers(ctx, CloseMeetTool, " If the meet should wait for them no longer, close it with `"+
		CloseMeetTool+"` and `now`.")
}

// awaitsSaid is [types.MeetAwaits.Said] after a sentence.
func awaitsSaid(awaits types.MeetAwaits) string {
	if said := awaits.Said(); said != "" {
		return " " + said
	}
	return ""
}

// calledSaid names the members still to join as a message was said, and that none
// misses it, "" for none.
func calledSaid(called []string) string {
	if len(called) == 0 {
		return ""
	}
	return " Still to join, with a run starting for each: " + membersSaid(called) + ". Each is told of your " +
		"message as it joins."
}

// peopleSaid names the people a message is for, and where they read it, "" for none.
func peopleSaid(people []string) string {
	if len(people) == 0 {
		return ""
	}
	return " " + membersSaid(people) + " can read it on the meet's page, if they are still there."
}

// membersSaid is keys in a sentence.
func membersSaid(keys []string) string {
	said := make([]words.Said, len(keys))
	for i, key := range keys {
		said[i] = words.Said(key)
	}
	return words.And(said)
}

// heardNext is what a run that heard messages does next: weigh and answer them, or
// put the meet's outcome, or say its word on the one that waits for it; or, where one
// of them is Crewlet's closing word, do what that word says is left.
func heardNext(ctx context.Context, heard MeetHeard) string {
	if closed(heard) {
		return "The meet is closed: its last message says how, and what is left to do."
	}
	next := personsSaid(heard.Messages) + "Weigh what they said against your task and whom you work for, then answer" +
		ifOffers(ctx, SpeakInMeetTool, " with `"+SpeakInMeetTool+"`")
	if heard.Outcome == 0 {
		next += ", or put the meet's outcome" + ifOffers(ctx, CloseMeetTool, " with `"+CloseMeetTool+"`") +
			" once it has settled what it was for"
	}
	return next + "." + awaitsSaid(heard.Awaits)
}

// personsSaid says of each person who wrote one of messages what they are to the run that
// heard it and to the meet, as a note of the message does (internal/agent/prompts); "" for
// none.
func personsSaid(messages []MeetMessage) string {
	var (
		said  string
		names []string
	)
	for _, m := range messages {
		if m.FromKind == "" || slices.Contains(names, m.From) {
			continue
		}
		names = append(names, m.From)
		if of := m.Relation.Said(m.From); of != "" {
			said += of + " "
		}
		said += types.MeetPersonSaid(m.From) + " "
	}
	return said
}

// closed reports whether heard holds Crewlet's word that the meet is closed.
func closed(heard MeetHeard) bool {
	return slices.ContainsFunc(heard.Messages, func(m MeetMessage) bool { return m.Kind == types.MeetKindClosing })
}

// render answers a, each message fenced as its writer's words. NONE IS THE READER'S
// OWN: a call hears the other members, and Crewlet.
func (a meetAnswer) render(ctx context.Context, turn *turnctx.Turn, tool string) (tools.Result, error) {
	read := newForeignRead(turn, turn.Seat.Handle())
	fenceMessages(read, a.Messages, "")
	return read.answer(ctx, tool, a, "")
}

// memberLabel is what the words of the member key names ([meet.Participant.Key],
// "" for Crewlet) are read as by the member mine names. THE WRITER IS THE
// MEMBER'S SEAT: a run's key is no seat's handle, and nothing that reads who
// wrote a text, the turn's memory among it, takes one. EACH MEMBER SPEAKS FOR
// ITSELF, so mine's words alone are the reader's own: another run of its seat is
// read as a colleague is, as a note of it is ([types.MeetMessage.Quoted]).
func memberLabel(read *foreignRead, key, mine string) provenance.Label {
	switch key {
	case "":
		return read.label(provenance.SourceMeetMessage, []provenance.Author{{Kind: iam.ActorSystem}}, false)
	case mine:
		return read.label(provenance.SourceMeetMessage,
			[]provenance.Author{read.writer(types.MeetSeatOf(key), iam.ActorAgent)}, false)
	}
	return types.ColleagueLabel(types.MeetSeatOf(key))
}

// fenceMessages fences the text of each message under the answer's `messages` as its
// writer's words: a member's, for the member mine ([memberLabel]), or a person's
// ([types.PersonLabel]). Empty text is not fenced.
func fenceMessages(read *foreignRead, messages []MeetMessage, mine string) {
	at := fieldPath{}.key("messages")
	for i, m := range messages {
		if m.Text == "" {
			continue
		}
		label := memberLabel(read, m.From, mine)
		if m.FromKind != "" {
			label = types.PersonLabel(m.FromKind, m.From)
		}
		read.adopt(label)
		read.fenceLabelled(at.index(i).key("text"), label, m.Text)
	}
}

// ---- wait_in_meet ------------------------------------------------------ //

// waitInMeet is `wait_in_meet`: a wait in the call for the meet's next
// message, or the run parked on it.
type waitInMeet struct{ desk MeetDesk }

var _ tools.SeatCallable = (*waitInMeet)(nil)

func (t *waitInMeet) Name() string { return WaitInMeetTool }

func (t *waitInMeet) Description() string {
	return fmt.Sprintf("Wait in this call for the next message of a meet you are in, up to %s. Other mail "+
		"for your run ends it early. At its bound it says what each of the others is doing: call it again, or go "+
		"on with your work, and a message then reaches you as a note at your next step. With `park` your run "+
		"stops instead, and the next message arrives as your next prompt, in this session.",
		meetDescriptionBound())
}

func (t *waitInMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"park":    map[string]any{"type": "boolean"},
		},
		"required": []any{"meet_id"},
	}
}

func (t *waitInMeet) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *waitInMeet) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	job, refusal := meetRun(ctx, turn, WaitInMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	id, refusal := meetArg(args, WaitInMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	heard, err := t.desk.Wait(ctx, turn, job, id, argBool(args, "park"), waitCallBound)
	if err != nil {
		return meetRefusal(ctx, WaitInMeetTool, err, "A message it would have handed you reaches you as a "+
			"note at your next step."), nil
	}
	answer := meetAnswer{Meet: id.String()}
	answer.heard(ctx, heard)
	return answer.render(ctx, turn, WaitInMeetTool)
}

// ---- leave_meet -------------------------------------------------------- //

// leaveMeet is `leave_meet`: the caller's seat out of a meet.
type leaveMeet struct{ desk MeetDesk }

var _ tools.SeatCallable = (*leaveMeet)(nil)

func (t *leaveMeet) Name() string { return LeaveMeetTool }

func (t *leaveMeet) Description() string {
	return "Leave a meet you are in: the others are told why, and no later message reaches you. A meet " +
		"left with fewer than two members closes."
}

func (t *leaveMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"why": map[string]any{"type": "string", "description": fmt.Sprintf("One line, at most %d "+
				"characters.", meet.MaxSummaryRunes)},
		},
		"required": []any{"meet_id"},
	}
}

func (t *leaveMeet) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *leaveMeet) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	job, refusal := meetRun(ctx, turn, LeaveMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	id, refusal := meetArg(args, LeaveMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	why, refusal := lineArg(args, "why", LeaveMeetTool, "why you leave", true)
	if refusal != nil {
		return *refusal, nil
	}
	gone, err := t.desk.Leave(ctx, turn, job, id, why)
	if err != nil {
		return meetRefusal(ctx, LeaveMeetTool, err, "You may still be in it: call it again."), nil
	}
	answer := meetAnswer{Meet: id.String()}
	if gone.Closing != nil {
		answer.heard(ctx, MeetHeard{Messages: []MeetMessage{*gone.Closing}})
	} else {
		answer.Next = "You left the meet: no later message of it reaches you."
	}
	if len(gone.Unheard) > 0 {
		answer.Next += " " + membersSaid(gone.Unheard) + " may not have got your reason: where they need it, write " +
			"it where the work lives."
	}
	return answer.render(ctx, turn, LeaveMeetTool)
}

// ---- close_meet -------------------------------------------------------- //

// closeMeet is `close_meet`: the meet's outcome put to everyone in it, which closes
// the meet once all of them are done, or the meet closed on the one that stands.
type closeMeet struct{ desk MeetDesk }

var _ tools.SeatCallable = (*closeMeet)(nil)

func (t *closeMeet) Name() string { return CloseMeetTool }

func (t *closeMeet) Description() string {
	return fmt.Sprintf("End a meet you are in: put its outcome to everyone in it, which says that you are done. "+
		"Crewlet asks each of the others whether they are too, and closes the meet once everyone is; one who is "+
		"not says what is missing, and the meet goes on. The call waits up to %s for what comes of it. `now` "+
		"closes the meet without them, on the outcome already put.", meetDescriptionBound())
}

func (t *closeMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"meet_outcome": map[string]any{"type": "string", "description": fmt.Sprintf("What the meet settled and "+
				"what is still open, at most %d characters. Not with `now`.", steer.MaxWakeRunes)},
			"wait": map[string]any{"type": "boolean", "description": "Default true. False goes on with your " +
				"work: what comes of it reaches you as a note."},
			"now": map[string]any{"type": "boolean"},
		},
		"required": []any{"meet_id"},
	}
}

func (t *closeMeet) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *closeMeet) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	job, refusal := meetRun(ctx, turn, CloseMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	id, refusal := meetArg(args, CloseMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	if argBool(args, "now") {
		if strings.TrimSpace(argString(args, "meet_outcome")) != "" {
			return failedArg("now", CloseMeetTool+": `now` closes the meet on the outcome already put to it, and "+
				"nobody would be asked about a new one. Put yours with `meet_outcome` alone, or leave it out."), nil
		}
		ended, err := t.desk.CloseNow(ctx, turn, job, id)
		if err != nil {
			return meetRefusal(ctx, CloseMeetTool, err, "The meet may still be open: call it again."), nil
		}
		return ended.answered(ctx, turn, id, CloseMeetTool, "")
	}
	outcome, refusal := wordsArg(args, "meet_outcome", CloseMeetTool, "what the meet settled", steer.MaxWakeRunes)
	if refusal != nil {
		return *refusal, nil
	}
	put, err := t.desk.PutOutcome(ctx, turn, job, id, outcome)
	if err != nil {
		return meetRefusal(ctx, CloseMeetTool, err, saidMaybe(ctx)), nil
	}
	said := fmt.Sprintf("Your outcome is message %d, and by it you are done.", put.Seq)
	if wait, set := argval.Bool(args["wait"]); put.Held || closed(put.Heard) || set && !wait {
		return put.answered(ctx, turn, id, CloseMeetTool, said)
	}
	return meetAnswer{Meet: id.String(), Sent: put.Seq}.waited(ctx, turn, t.desk, job, id, CloseMeetTool, said)
}

// saidMaybe is what is left to say of a message that may be in the meet without having
// reached every member.
func saidMaybe(ctx context.Context) string {
	return "It may be in the meet without reaching every member: read the meet before you say it again" +
		ifOffers(ctx, ReadMeetTool, ", with `"+ReadMeetTool+"`") + "."
}

// answered is e as the call of tool in meet id answers it: said, what the call did,
// then what it hears back.
func (e MeetEnding) answered(ctx context.Context, turn *turnctx.Turn, id uuid.UUID, tool, said string) (
	tools.Result, error) {

	answer := meetAnswer{Meet: id.String(), Sent: e.Seq}
	answer.heard(ctx, e.Heard)
	switch {
	case closed(e.Heard):
	case e.Held:
		answer.Next = heldNext(ctx, tool, e)
	case said != "":
		answer.Next = said + " " + answer.Next
	}
	return answer.render(ctx, turn, tool)
}

// heldNext is what the caller of tool does after a call that was held
// ([MeetEnding]): what was said to it is in the answer's messages, or on its way.
func heldNext(ctx context.Context, tool string, held MeetEnding) string {
	where := "It is in `messages`."
	if len(held.Heard.Messages) == 0 {
		where = "It reaches you as a note at your next step" + ifOffers(ctx, ReadMeetTool,
			fmt.Sprintf(", or read it now with `%s` and `after` %d", ReadMeetTool, held.After)) + "."
	}
	return "THIS CALL CHANGED NOTHING: something was said to you in the meet that had not reached you as you made " +
		"it. " + where + " " + personsSaid(held.Heard.Messages) + "Weigh it, then answer it, or call `" + tool +
		"` again, as you did or changed."
}

// ---- answer_meet_outcome ----------------------------------------------- //

// answerMeetOutcome is `answer_meet_outcome`: whether the caller is done with the
// outcome put to a meet, or what is missing.
type answerMeetOutcome struct{ desk MeetDesk }

var _ tools.SeatCallable = (*answerMeetOutcome)(nil)

func (t *answerMeetOutcome) Name() string { return AnswerMeetOutcomeTool }

func (t *answerMeetOutcome) Description() string {
	return "Say whether you are done with the outcome put to a meet you are in: `done` true once you have said and " +
		"got all you needed from it. With false, say what is `missing`: everyone in the meet is told, and it goes " +
		"on. The meet closes once everyone in it is done."
}

func (t *answerMeetOutcome) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"done":    map[string]any{"type": "boolean"},
			"missing": map[string]any{"type": "string", "description": fmt.Sprintf("At most %d characters.",
				steer.MaxWakeRunes)},
		},
		"required": []any{"meet_id", "done"},
	}
}

func (t *answerMeetOutcome) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *answerMeetOutcome) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	job, refusal := meetRun(ctx, turn, AnswerMeetOutcomeTool)
	if refusal != nil {
		return *refusal, nil
	}
	id, refusal := meetArg(args, AnswerMeetOutcomeTool)
	if refusal != nil {
		return *refusal, nil
	}
	done, set := argval.Bool(args["done"])
	missing := strings.TrimSpace(argString(args, "missing"))
	switch {
	case !set:
		return failedArg("done", AnswerMeetOutcomeTool+" needs `done`: true, or false with what is `missing`."), nil
	case done && missing != "":
		return failedArg("missing", AnswerMeetOutcomeTool+": `missing` is what keeps you from being done, so it goes "+
			"with `done` false. Nothing was recorded."), nil
	case done:
		ended, err := t.desk.SayDone(ctx, turn, job, id)
		if err != nil {
			return meetRefusal(ctx, AnswerMeetOutcomeTool, err, "It may not be recorded: call it again."), nil
		}
		return ended.answered(ctx, turn, id, AnswerMeetOutcomeTool, "You are done with the outcome.")
	}
	missing, refusal = wordsArg(args, "missing", AnswerMeetOutcomeTool, "what is missing", steer.MaxWakeRunes)
	if refusal != nil {
		return *refusal, nil
	}
	said, err := t.desk.SayMissing(ctx, turn, job, id, missing)
	if err != nil {
		return meetRefusal(ctx, AnswerMeetOutcomeTool, err, saidMaybe(ctx)), nil
	}
	said.Heard.Awaits = types.MeetAwaits{} // ITS WORD ON THE OUTCOME IS WHAT IT JUST GAVE.
	return said.answered(ctx, turn, id, AnswerMeetOutcomeTool, "Everyone in the meet is told what is missing.")
}

// ---- read_meet --------------------------------------------------------- //

// readMeet is `read_meet`: a meet's messages in order.
type readMeet struct{ desk MeetDesk }

var _ tools.SeatCallable = (*readMeet)(nil)

func (t *readMeet) Name() string { return ReadMeetTool }

func (t *readMeet) Description() string {
	return "Read a meet you called or were called to: what it was for, who was in it by key (a handle, " +
		"or `seat/turn id` for a run) and is done with its outcome, and its messages in order, the outcome's " +
		"among them. `after` reads only the messages past that number."
}

func (t *readMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"after":   map[string]any{"type": "integer", "minimum": 0},
		},
		"required": []any{"meet_id"},
	}
}

func (t *readMeet) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *readMeet) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	// A READ NEEDS THE RUN ALONE, never the job that asks: a seat that missed a
	// meet reads it from a later run of its own.
	if turn == nil || turn.RunID == "" || turn.Seat == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), ReadMeetTool+" is unavailable here: it reads "+
			"a meet for a seat's executor run, and this call was not made by one."), nil
	}
	id, refusal := meetArg(args, ReadMeetTool)
	if refusal != nil {
		return *refusal, nil
	}
	after := max(argInt(args, "after", 0), 0)
	got, err := t.desk.Read(ctx, turn, id, after)
	if errors.Is(err, ErrMeetUnheard) {
		return refusedBy(tools.RefusalUnavailable, fmt.Errorf("%w: %w", waits(), err), ReadMeetTool+
			" read nothing of that meet, and a node that keeps the company's history did not answer: the "+
			"meet may be there, so this is NOT an unknown meet. Try again shortly."), nil
	}
	if err != nil {
		return meetRefusal(ctx, ReadMeetTool, err, ""), nil
	}
	read, mine := newForeignRead(turn, turn.Seat.Handle()), got.memberOf(turn)
	// The summary is a name, the caller's: the envelope says whose.
	if got.Summary != "" {
		read.adopt(memberLabel(read, got.CalledBy, mine))
	}
	fenceMessages(read, got.Messages, mine)
	return read.answer(ctx, ReadMeetTool, got, "")
}

// memberOf is the key of the member turn's run reads m as: the run's own where
// it is in the meet as one of the caller's runs, else its seat's, whose place a
// later run of the seat reads its own words in.
func (m MeetRead) memberOf(turn *turnctx.Turn) string {
	run := meet.Participant{Seat: turn.Seat.Handle(), Run: turn.RunID}.Key()
	if slices.ContainsFunc(m.Participants, func(p MeetSeat) bool { return p.Seat == run }) {
		return run
	}
	return turn.Seat.Handle()
}
