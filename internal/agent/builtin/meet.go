package builtin

import (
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
// member said as its seat's words (ADR-0040, [memberLabel]).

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

	// Leave takes the caller's seat out of the meet, why being its words, and
	// answers the members who may not have got them.
	Leave(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, why string) (unheard []string, err error)

	// Close closes the meet with outcome, then waits up to bound until every
	// joined seat has answered it or left; zero answers at once. Something said to
	// the closer that its run has not been handed leaves the meet open
	// ([MeetAnswered.Unread]).
	Close(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, outcome string,
		bound time.Duration) (MeetAnswered, error)

	// Answer confirms or objects to a closed meet's outcome, once.
	Answer(ctx context.Context, turn *turnctx.Turn, job string, id uuid.UUID, verdict meet.Verdict,
		reason string) error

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

// MeetColleague is one colleague called, and whether the caller needs them.
type MeetColleague struct {
	Seat   string
	Needed bool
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
// of it with its Reason.
type MeetSeat struct {
	Seat   string      `json:"seat"`
	Needed bool        `json:"needed"`
	State  meet.State  `json:"state"`
	How    meet.How    `json:"how,omitempty"`
	Reason meet.Reason `json:"reason,omitempty"`
}

// MeetSaid is one message: To empty is everyone.
type MeetSaid struct {
	Text       string
	To         []string
	AsksAnswer bool
}

// MeetSpoken is what a message came to: its number, the members it went to,
// those called and still to join, told of it as they do, those out of the meet
// with why, and whether it was the last the budget allows, after which the
// engine closed the meet. Whether a member's run takes it is decided later, on
// that member's node: one that cannot comes back to the speaker as the engine's
// message in the meet.
type MeetSpoken struct {
	Seq    int
	To     []string
	Called []string
	Absent []MeetAbsent
	Closed bool
}

// MeetAbsent is a member a message did not go to, being out of the meet, and
// why: never one still to join ([MeetSpoken.Called]).
type MeetAbsent struct {
	Seat   string      `json:"seat"`
	Reason meet.Reason `json:"reason"`
}

// MeetHeard is what a wait came to: the messages heard, how it ended, and at
// its bound the seats asked and not yet answered.
type MeetHeard struct {
	Messages []MeetMessage
	Ended    MeetWaitEnd
	Owed     []string
}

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
// seat that left or could not take a message, or a close.
type MeetMessage struct {
	Seq        int       `json:"seq"`
	From       string    `json:"from,omitempty"`
	To         []string  `json:"to,omitempty"`
	Text       string    `json:"text" untrusted:"fence"`
	AsksAnswer bool      `json:"asks_answer,omitempty"`
	Closing    bool      `json:"closing,omitempty"`
	At         time.Time `json:"at,omitzero"`
}

// MeetAnswered is a close's answers, as far as they came in, and the joined
// seats that have not answered. Unread, where set, is a close that left the meet
// OPEN, with neither.
type MeetAnswered struct {
	Answers []MeetAnswer
	Owed    []string
	Unread  *MeetUnread
}

// MeetUnread is why a close left its meet open: something was said in it to the
// closer that its run had not been handed, so the outcome was written without it.
// Each message does so once. Heard is what came of waiting a moment for it, and
// After the last message the run had been handed, which a read of the meet starts
// past.
type MeetUnread struct {
	Heard MeetHeard
	After int
}

// MeetAnswer is one seat's answer to a meet's outcome.
type MeetAnswer struct {
	Seat    string       `json:"seat"`
	Verdict meet.Verdict `json:"verdict"`
	Reason  string       `json:"reason,omitempty" untrusted:"fence"`
	At      time.Time    `json:"at,omitzero"`
}

// MeetRead is a meet as `read_meet` answers it, from its event rows: what it
// was for, who was in it, its messages in order, and its outcome with the
// seats' answers. Incomplete, where set, says why some of it may be missing,
// so a message not read is never taken for one never said.
type MeetRead struct {
	Meet         string           `json:"meet_id"`
	Summary      string           `json:"summary" untrusted:"name"`
	CalledBy     string           `json:"called_by"`
	OpenedAt     time.Time        `json:"opened_at,omitzero"`
	ClosedAt     time.Time        `json:"closed_at,omitzero"`
	ClosedBy     string           `json:"closed_by,omitempty"`
	CloseReason  meet.CloseReason `json:"close_reason,omitempty"`
	MeetOutcome  string           `json:"meet_outcome,omitempty" untrusted:"fence"`
	Participants []MeetSeat       `json:"participants"`
	Messages     []MeetMessage    `json:"messages"`
	Answers      []MeetAnswer     `json:"answers,omitempty"`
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
	// MeetRefusedNotClosed is an answer to an outcome not yet given.
	MeetRefusedNotClosed MeetRefusal = "not_closed"
	// MeetRefusedAnswered is a second answer to one outcome.
	MeetRefusedAnswered MeetRefusal = "answered"
	// MeetRefusedBudget is a message past the meet's budget.
	MeetRefusedBudget MeetRefusal = "budget"
	// MeetRefusedEveryoneWaits is a wait that would leave every member waiting.
	MeetRefusedEveryoneWaits MeetRefusal = "everyone_waits"
	// MeetRefusedMeetsFull is a call from a run in as many meets as a run may
	// be.
	MeetRefusedMeetsFull MeetRefusal = "meets_full"
	// MeetRefusedCallerDone is a caller whose own job is no longer running.
	MeetRefusedCallerDone MeetRefusal = "caller_done"
	// MeetRefusedInvalid is an argument the record does not take: `to` naming
	// a seat not in the meet, or a closer answering its own outcome.
	MeetRefusedInvalid MeetRefusal = "invalid"
)

// MeetRefusals is the closed set.
var MeetRefusals = []MeetRefusal{MeetRefusedUnknown, MeetRefusedNotIn, MeetRefusedLeft, MeetRefusedClosed,
	MeetRefusedNotClosed, MeetRefusedAnswered, MeetRefusedBudget, MeetRefusedEveryoneWaits, MeetRefusedMeetsFull,
	MeetRefusedCallerDone, MeetRefusedInvalid}

// Valid reports whether r is one of [MeetRefusals].
func (r MeetRefusal) Valid() bool { return slices.Contains(MeetRefusals, r) }

// class is the refusal class a model and a person's surface read r as.
func (r MeetRefusal) class() tools.Refusal {
	switch r {
	case MeetRefusedUnknown:
		return tools.RefusalNotFound
	case MeetRefusedNotIn:
		return tools.RefusalForbidden
	case MeetRefusedLeft, MeetRefusedCallerDone:
		return tools.RefusalNotRunning
	case MeetRefusedClosed, MeetRefusedEveryoneWaits, MeetRefusedMeetsFull:
		return tools.RefusalConflict
	case MeetRefusedNotClosed:
		return tools.RefusalNotReady
	case MeetRefusedAnswered:
		return tools.RefusalAlreadyAnswered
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
// delivers, since an outcome reaches the work only when its closer posts it.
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
			out = append(out, s.Seat+couldOr(refused, " could join", " joined")+" in its run on this work")
		case inMeet(s):
			out = append(out, s.Seat+couldOr(refused, " had room for", " has")+" a run starting for the meet")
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
// other than the caller's, named once. None is a call of runs alone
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
		needed := true
		if v, ok := argval.Bool(fields["needed"]); ok {
			needed = v
		}
		out = append(out, MeetColleague{Seat: seat.Handle, Needed: needed})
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
				"description": "Keys; everyone when absent."},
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
	spoken, err := t.desk.Speak(ctx, turn, job, id, MeetSaid{Text: text, To: to,
		AsksAnswer: argBool(args, "asks_answer")})
	if err != nil {
		return meetRefusal(ctx, SpeakInMeetTool, err, "It may be in the meet without reaching every member: "+
			"read the meet before you say it again"+ifOffers(ctx, ReadMeetTool, ", with `"+ReadMeetTool+"`")+
			"."), nil
	}
	answer := meetAnswer{Meet: id.String(), Sent: spoken.Seq, To: spoken.To, Called: spoken.Called,
		Absent: spoken.Absent}
	switch {
	case spoken.Closed:
		answer.Next = "Your message was delivered, and it spent the meet's budget, so Crewlet closed the " +
			"meet: whoever called it writes the outcome where the work lives, citing it, with what is still open."
		return answer.render(ctx, turn, SpeakInMeetTool)
	case !argBool(args, "wait"):
		answer.Next = "Your message is sent." + calledSaid(spoken.Called) + " An answer reaches you as a note at " +
			"your next step" + ifOffers(ctx, WaitInMeetTool, ", or now with `"+WaitInMeetTool+"`") + "."
		return answer.render(ctx, turn, SpeakInMeetTool)
	}
	heard, err := t.desk.Wait(ctx, turn, job, id, false, waitCallBound)
	if err != nil {
		answer.Next = "Your message is sent." + calledSaid(spoken.Called) + " The wait after it did not start: " +
			meetRefusal(ctx, SpeakInMeetTool, err, "").Output
		return answer.render(ctx, turn, SpeakInMeetTool)
	}
	answer.heard(ctx, heard)
	return answer.render(ctx, turn, SpeakInMeetTool)
}

// meetIDParam is the schema of every tool's `meet_id`.
func meetIDParam() map[string]any {
	return map[string]any{"type": "string"}
}

// meetAnswer is what `speak_in_meet`, `wait_in_meet` and `close_meet`
// answer: the message sent, whom it went to, who is still to join and who is
// out of the meet, what was heard, a close's answers, the seats still owing
// one, and what to do next.
type meetAnswer struct {
	Meet     string        `json:"meet_id"`
	Sent     int           `json:"sent,omitempty"`
	To       []string      `json:"to,omitempty"`
	Called   []string      `json:"called,omitempty"`
	Absent   []MeetAbsent  `json:"absent,omitempty"`
	Ended    MeetWaitEnd   `json:"wait,omitempty"`
	Messages []MeetMessage `json:"messages,omitempty"`
	Answers  []MeetAnswer  `json:"answers,omitempty"`
	Owed     []string      `json:"not_answered,omitempty"`
	Next     string        `json:"next"`
}

// heard records a wait's end in a, with its next step.
func (a *meetAnswer) heard(ctx context.Context, heard MeetHeard) {
	a.Ended, a.Messages, a.Owed = heard.Ended, heard.Messages, heard.Owed
	again := ifOffers(ctx, WaitInMeetTool, " call `"+WaitInMeetTool+"` again,")
	switch heard.Ended {
	case MeetHeardOtherMail:
		a.Next = "Other mail reached your run: it reaches you at your next step. Read it, then" + again +
			" if you still need the meet's answer."
	case MeetHeardNothing:
		a.Next = "No message yet." + owedSaid(heard.Owed) + " Wait again," + again + " park with `park`, or " +
			"go on with your work: a message reaches you as a note at your next step."
	case MeetHeardParked:
		a.Next = "Your run is parked on the meet. END YOUR TURN NOW: do not call `" + toolname.SubmitWork +
			"`. The meet's next message arrives as your next prompt, in this session."
	default:
		a.Next = heardNext(ctx, heard)
	}
}

// owedSaid names the seats asked and not yet answered, "" for none.
func owedSaid(owed []string) string {
	if len(owed) == 0 {
		return ""
	}
	return " Not answered yet: " + membersSaid(owed) + "."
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

// membersSaid is keys in a sentence.
func membersSaid(keys []string) string {
	said := make([]words.Said, len(keys))
	for i, key := range keys {
		said[i] = words.Said(key)
	}
	return words.And(said)
}

// heardNext is what a run that heard messages does next: answer, or, where one of
// them is Crewlet's closing word, do what that word asks of it, which alone says
// how the meet closed and whether this run is asked to answer an outcome: the
// tools for either are named here.
func heardNext(ctx context.Context, heard MeetHeard) string {
	if slices.ContainsFunc(heard.Messages, func(m MeetMessage) bool { return m.Closing }) {
		return "The meet is closed: its last message says how, and what is asked of you." +
			ifOffers(ctx, ReadMeetTool, " Read the outcome, where it has one, with `"+ReadMeetTool+"`.") +
			ifOffers(ctx, AnswerMeetOutcomeTool, " Where you are asked to confirm or object, do it with `"+
				AnswerMeetOutcomeTool+"`.")
	}
	return "Weigh what they said against your task and whom you work for, then answer" +
		ifOffers(ctx, SpeakInMeetTool, " with `"+SpeakInMeetTool+"`") + ", or close the meet once it has " +
		"settled what it was for."
}

// render answers a, each message fenced as its member's words and each
// answer's reason as its seat's. NONE IS THE READER'S OWN: a wait hears the
// other members, and a close their answers.
func (a meetAnswer) render(ctx context.Context, turn *turnctx.Turn, tool string) (tools.Result, error) {
	read := newForeignRead(turn, turn.Seat.Handle())
	fenceMessages(read, a.Messages, "")
	fenceAnswers(read, a.Answers, "")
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

// fenceSaid fences the string at path as what the member key names said, for the
// member mine ([memberLabel]). Empty text is not fenced.
func fenceSaid(read *foreignRead, path fieldPath, key, mine, text string) {
	if text == "" {
		return
	}
	label := memberLabel(read, key, mine)
	read.adopt(label)
	read.fenceLabelled(path, label, text)
}

// fenceMessages fences the text of each message under the answer's `messages`
// as its member's words, for the member mine.
func fenceMessages(read *foreignRead, messages []MeetMessage, mine string) {
	at := fieldPath{}.key("messages")
	for i, m := range messages {
		fenceSaid(read, at.index(i).key("text"), m.From, mine, m.Text)
	}
}

// fenceAnswers fences the reason of each answer under the answer's `answers`
// as its seat's words, for the member mine.
func fenceAnswers(read *foreignRead, answers []MeetAnswer, mine string) {
	at := fieldPath{}.key("answers")
	for i, a := range answers {
		fenceSaid(read, at.index(i).key("reason"), a.Seat, mine, a.Reason)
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
		"for your run ends it early. At its bound, call it again or go on with your work: a message then "+
		"reaches you as a note at your next step. With `park` your run stops instead, and the next message "+
		"arrives as your next prompt, in this session.", meetDescriptionBound())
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
	unheard, err := t.desk.Leave(ctx, turn, job, id, why)
	if err != nil {
		return meetRefusal(ctx, LeaveMeetTool, err, "You may still be in it: call it again."), nil
	}
	said := "You left meet " + id.String() + ": the others are told, and no later message reaches you."
	if len(unheard) > 0 {
		said += " " + strings.Join(unheard, ", ") + " may not have got your reason: where they need it, write it " +
			"where the work lives."
	}
	return tools.Result{Output: said}, nil
}

// ---- close_meet -------------------------------------------------------- //

// closeMeet is `close_meet`: the meet closed with its outcome.
type closeMeet struct{ desk MeetDesk }

var _ tools.SeatCallable = (*closeMeet)(nil)

func (t *closeMeet) Name() string { return CloseMeetTool }

func (t *closeMeet) Description() string {
	return fmt.Sprintf("Close a meet you are in with its outcome. The other seats confirm or object with `%s`; "+
		"`wait` waits in this call until each has answered, up to %s. Then post the outcome once "+
		"where the work lives (its work item, change or page, or chat where it has none), citing the meet "+
		"and naming who confirmed, who objected and why, and who did not answer.", AnswerMeetOutcomeTool,
		meetDescriptionBound())
}

func (t *closeMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"meet_outcome": map[string]any{"type": "string", "description": fmt.Sprintf("What the meet settled and "+
				"what is still open, at most %d characters.", steer.MaxWakeRunes)},
			"wait": map[string]any{"type": "boolean"},
		},
		"required": []any{"meet_id", "meet_outcome"},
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
	outcome, refusal := wordsArg(args, "meet_outcome", CloseMeetTool, "what the meet settled", steer.MaxWakeRunes)
	if refusal != nil {
		return *refusal, nil
	}
	var bound time.Duration
	if argBool(args, "wait") {
		bound = waitCallBound
	}
	answered, err := t.desk.Close(ctx, turn, job, id, outcome, bound)
	if err != nil {
		return meetRefusal(ctx, CloseMeetTool, err, "The meet may still be open: call it again."), nil
	}
	if answered.Unread != nil {
		return stillOpen(ctx, id, *answered.Unread).render(ctx, turn, CloseMeetTool)
	}
	return meetAnswer{Meet: id.String(), Answers: answered.Answers, Owed: answered.Owed,
		Next: "The meet is closed. Post its outcome once where the work lives, citing meet " + id.String() +
			", and naming who confirmed, who objected and why, and who did not answer." +
			owedSaid(answered.Owed) + unreadObjections(ctx, answered.Answers)}.render(ctx, turn, CloseMeetTool)
}

// stillOpen answers a close of meet id that left it open: what was said to the
// closer and had not reached it, or where that is read, and that the close is made
// again. A meet somebody else closed meanwhile is answered as closed.
func stillOpen(ctx context.Context, id uuid.UUID, unread MeetUnread) meetAnswer {
	answer := meetAnswer{Meet: id.String(), Messages: unread.Heard.Messages}
	where := "It is in `messages`."
	switch {
	case slices.ContainsFunc(answer.Messages, func(m MeetMessage) bool { return m.Closing }):
		answer.Next = heardNext(ctx, unread.Heard)
		return answer
	case len(answer.Messages) == 0:
		where = "It reaches you as a note at your next step" + ifOffers(ctx, ReadMeetTool,
			fmt.Sprintf(", or read it now with `%s` and `after` %d", ReadMeetTool, unread.After)) + "."
	}
	answer.Next = "THE MEET IS STILL OPEN: something was said to you in it that had not reached you as you " +
		"closed it. " + where + " Weigh it, then answer it or close the meet again, with your outcome as it " +
		"was or changed."
	return answer
}

// unreadObjections names the seats whose objection came without the reason it
// carries, which the meet's record holds apart from the answer, "" for none.
func unreadObjections(ctx context.Context, answers []MeetAnswer) string {
	var unread []words.Said
	for _, a := range answers {
		if a.Verdict == meet.VerdictObject && a.Reason == "" {
			unread = append(unread, words.Said(a.Seat))
		}
	}
	if len(unread) == 0 {
		return ""
	}
	return " Why " + words.And(unread) + " objected could not be read yet" +
		ifOffers(ctx, ReadMeetTool, ": read it with `"+ReadMeetTool+"`") + "."
}

// ---- answer_meet_outcome ----------------------------------------------- //

// answerMeetOutcome is `answer_meet_outcome`: a confirmation or an objection.
type answerMeetOutcome struct{ desk MeetDesk }

var _ tools.SeatCallable = (*answerMeetOutcome)(nil)

func (t *answerMeetOutcome) Name() string { return AnswerMeetOutcomeTool }

func (t *answerMeetOutcome) Description() string {
	return "Confirm or object, once for your seat, to the outcome a colleague closed a meet you were in with. An " +
		"objection needs its reason, which the closer's post carries; it does not reopen the meet."
}

func (t *answerMeetOutcome) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": meetIDParam(),
			"verdict": map[string]any{"type": "string",
				"enum": []any{string(meet.VerdictConfirm), string(meet.VerdictObject)}},
			"reason": map[string]any{"type": "string", "description": fmt.Sprintf("At most %d characters.",
				steer.MaxWakeRunes)},
		},
		"required": []any{"meet_id", "verdict"},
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
	verdict := meet.Verdict(strings.TrimSpace(argString(args, "verdict")))
	if !verdict.Valid() {
		return failedArg("verdict", AnswerMeetOutcomeTool+" needs `verdict`, `"+string(meet.VerdictConfirm)+
			"` or `"+string(meet.VerdictObject)+"`."), nil
	}
	reason := ""
	if verdict == meet.VerdictObject || strings.TrimSpace(argString(args, "reason")) != "" {
		reason, refusal = wordsArg(args, "reason", AnswerMeetOutcomeTool, "why you object", steer.MaxWakeRunes)
		if refusal != nil {
			return *refusal, nil
		}
	}
	if err := t.desk.Answer(ctx, turn, job, id, verdict, reason); err != nil {
		return meetRefusal(ctx, AnswerMeetOutcomeTool, err, "Your answer may not be recorded: call it "+
			"again."), nil
	}
	said := "confirmed"
	if verdict == meet.VerdictObject {
		said = "objected to"
	}
	return tools.Result{Output: "You " + said + " meet " + id.String() + "'s outcome. Its closer posts the " +
		"outcome where the work lives, naming your answer."}, nil
}

// ---- read_meet --------------------------------------------------------- //

// readMeet is `read_meet`: a meet's messages in order.
type readMeet struct{ desk MeetDesk }

var _ tools.SeatCallable = (*readMeet)(nil)

func (t *readMeet) Name() string { return ReadMeetTool }

func (t *readMeet) Description() string {
	return "Read a meet you called or were called to: what it was for, who was in it by key (a handle, " +
		"or `seat/turn id` for a run), its messages in order, and its outcome with who confirmed or " +
		"objected. `after` reads only the messages past that number."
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
	if got.ClosedBy != "" {
		fenceSaid(read, fieldPath{}.key("meet_outcome"), got.ClosedBy, mine, got.MeetOutcome)
	}
	fenceMessages(read, got.Messages, mine)
	fenceAnswers(read, got.Answers, mine)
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
