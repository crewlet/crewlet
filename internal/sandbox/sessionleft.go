package sandbox

import (
	"errors"
	"slices"
	"strings"
)

// SessionLeft is what a take reads of the session it packs that its harness's
// resume leaves its model without, or that this build cannot place.
type SessionLeft struct {
	// Read says the session's main thread was read whole: false says nothing.
	Read bool
	// OwnCalls is the tools, each once, whose calls were under way as the
	// session ends: the harness's own, which the round's log never saw
	// ([SessionCapture.OwnCalls]).
	OwnCalls []string
	// UnknownForm is the first kind of record or field of the session that the
	// model of its harness's resume does not know, "" where it knows each: what
	// its resume makes of such a session cannot be told.
	UnknownForm string
}

// OwnCallsMax is the most tools a capture names whose calls were under way. A
// reply that calls more than sixteen different tools at once is past any a
// recorded session holds; past it the words of a cut-off session stand alone.
const OwnCallsMax = 16

// ownCallNameMax is the longest tool name kept, a model API's own bound on one.
const ownCallNameMax = 128

// OwnCallNamed reports whether name is a tool's name as a harness writes one,
// never words of another kind: the box writes the session it is read from.
func OwnCallNamed(name string) bool {
	return name != "" && len(name) <= ownCallNameMax && !strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-'
	})
}

// HoldingsOutcome is what a reading asked for a relaunch answered of the calls it
// asked about, as `crewlet.executor.session.holdings` counts it.
type HoldingsOutcome string

const (
	// HoldingsHeld is a reading that held every asked call.
	HoldingsHeld HoldingsOutcome = "held"
	// HoldingsPart is one that held some or none: each other is told again.
	HoldingsPart HoldingsOutcome = "part"
	// HoldingsUnknownForm is no reading of a session holding a kind of record or
	// a field the model of its harness's resume does not know.
	HoldingsUnknownForm HoldingsOutcome = "unknown_form"
	// HoldingsCannotTell is none of a session of a shape on which the resume's
	// model gives no answer.
	HoldingsCannotTell HoldingsOutcome = "cannot_tell"
	// HoldingsUnread is none for any other reason, which its log line says.
	HoldingsUnread HoldingsOutcome = "unread"
)

// HoldingsOutcomes is every outcome.
var HoldingsOutcomes = []HoldingsOutcome{HoldingsHeld, HoldingsPart, HoldingsUnknownForm, HoldingsCannotTell,
	HoldingsUnread}

// Valid reports whether o is one of [HoldingsOutcomes].
func (o HoldingsOutcome) Valid() bool { return slices.Contains(HoldingsOutcomes, o) }

// HoldingsUnreadOf is the outcome of a reading that answered err: the one err
// says ([HoldingsRefusal]), else [HoldingsUnread]. reason is which shape a
// [HoldingsCannotTell] is of, "" for any other outcome.
func HoldingsUnreadOf(err error) (outcome HoldingsOutcome, reason string) {
	if refusal, ok := errors.AsType[HoldingsRefusal](err); ok {
		switch says := refusal.HoldingsOutcome(); {
		case says == HoldingsCannotTell:
			return says, refusal.HoldingsReason()
		case says.Valid():
			return says, ""
		}
	}
	return HoldingsUnread, ""
}

// HoldingsRefusal is an error of a reading that says which outcome it is, and
// which shape of the session made it so: one word of a fixed list, since a
// metric counts by it.
type HoldingsRefusal interface {
	error
	HoldingsOutcome() HoldingsOutcome
	HoldingsReason() string
}

// CutOffCalls is the tools of the harness's own whose calls were under way as
// r's job was cut off, as its final capture read them: what the copy of the
// session in the job's box lacks as the capture does. Nil where no capture of
// the ended job says.
func (r PendingRun) CutOffCalls() []string {
	for _, c := range []*SessionCapture{r.Kept, r.Capture} {
		if c != nil && c.Launch == r.LaunchID && c.LaunchSeq == r.LaunchSeq && c.Final && c.Interrupted {
			return c.OwnCalls
		}
	}
	return nil
}

// shortResume is how many tokens fewer the run's first request held than the
// session it continued had last carried, zero where it held three quarters of
// them or more, or where nothing says: a session of its own, one that restarted
// at a compaction since its launch read it, or a request not measured. Where the
// record measures the job itself, what the read that put it there found.
//
// A QUARTER, a judgement: a continued session's first request holds all of it and
// a message more, so any fewer is words left out, but thinking a model drops at a
// new message and another model's count of the same words both fall below that.
func (r PendingRun) shortResume(result Result) int64 {
	carried := r.Launch.Context
	switch {
	case r.Launch.SessionStart != SessionStartContinued, carried.ContextTokens() == 0:
		return 0
	case carried.Source == MeasureRequest && carried.Launch == r.LaunchID:
		return r.Launch.ShortResume
	case result.FirstRequest <= 0:
		return 0
	}
	if RestartedSince(r.Launch.RestartBasis(), result.ResumedCount) || result.FirstRequest*4 >= carried.Tokens*3 {
		return 0
	}
	return carried.Tokens - result.FirstRequest
}
