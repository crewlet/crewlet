package executorkeep

import (
	"fmt"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/words"
)

// AN END IS NEVER LOST FOR ITS DETAIL (package doc): one table says what each
// part of an ending is held to, and a part outside it is left out alone.

// Left is a part of a turn's end that was left out of it: the key the record
// holds it under, and why it could not be kept.
type Left struct{ Part, Why string }

// String is the part and why, as a log line names it.
func (l Left) String() string { return l.Part + ": " + l.Why }

// endingPart is one bounded part of an [Ending]: its key in the record, what is
// wrong with it, and how it is left out.
type endingPart struct {
	key   string
	check func(Ending) error
	leave func(*Ending)
}

// endingParts is every bounded part but the outcome, which no end is without
// ([Ending.Held]). TestEveryPartOfAnEndingIsHeldToARule holds it to the struct.
var endingParts = []endingPart{
	{"decision", func(e Ending) error { return optionalWord(e.Decision) }, func(e *Ending) { e.Decision = "" }},
	{"handed_to", func(e Ending) error { return within(e.HandedTo, TurnIDMaxBytes) },
		func(e *Ending) { e.HandedTo = "" }},
	{"delivered_to", func(e Ending) error { return optionalWord(e.DeliveredTo) },
		func(e *Ending) { e.DeliveredTo = "" }},
	{"delivered_also", checkDeliveredAlso, func(e *Ending) { e.DeliveredAlso = nil }},
	{"completed_work", func(e Ending) error { return within(e.CompletedWork, CompletedWorkMaxBytes) },
		func(e *Ending) { e.CompletedWork = "" }},
	{"blocked_on", func(e Ending) error { return within(e.BlockedOn, BlockedOnMaxBytes) },
		func(e *Ending) { e.BlockedOn = "" }},
	{"stopped_by", func(e Ending) error { return within(e.StoppedBy, ActorMaxBytes) },
		func(e *Ending) { e.StoppedBy = "" }},
	{"stop_reason", func(e Ending) error { return within(e.StopReason, StopReasonMaxBytes) },
		func(e *Ending) { e.StopReason = "" }},
	{"failure", func(e Ending) error { return within(e.Failure, FailureMaxBytes) },
		func(e *Ending) { e.Failure = "" }},
	{"unkept", checkUnkept, func(e *Ending) { e.Unkept = nil }},
	{"last_word", func(e Ending) error {
		if e.LastWord == nil {
			return nil
		}
		return checkPlace(e.LastWord.LaunchSeq, e.LastWord.CaptureSeq)
	}, func(e *Ending) { e.LastWord = nil }},
	{"spent_sessions", checkSpent, func(e *Ending) { e.SpentSessions = nil }},
	{"unstarted", func(e Ending) error {
		if u := e.Unstarted; u != nil && !u.Within() {
			return fmt.Errorf("it counts %d runs, and it holds 0 to %d of a valid UTF-8 id of 1 to %d bytes",
				u.Times, UnstartedLimit, SessionIDMaxBytes)
		}
		return nil
	}, func(e *Ending) { e.Unstarted = nil }},
	{"not_continued", checkNotContinued, func(e *Ending) { e.NotContinued = nil }},
	{"summary", func(e Ending) error {
		if e.Summary == nil {
			return nil
		}
		return e.Summary.Validate()
	}, func(e *Ending) { e.Summary = nil }},
	{"kept_on", func(e Ending) error { return within(e.KeptOn, NodeIDMaxBytes) },
		func(e *Ending) { e.KeptOn = "" }},
}

// Held is the ending as a record can hold it, and each part that had to be left
// out for being outside its bound. What the executor log's applier writes a
// record through, so the rule reads nothing but the record: AN OUTCOME THIS
// BUILD DOES NOT KNOW IS HELD where its form is a word's, or a node of an older
// build would write another row than a newer one's. One that is no word is held
// as [OutcomeLost].
func (e Ending) Held() (Ending, []Left) {
	var left []Left
	if err := checkWord(string(e.Outcome)); err != nil {
		e.Outcome, left = OutcomeLost, append(left, Left{Part: "outcome", Why: err.Error()})
	}
	for _, part := range endingParts {
		if err := part.check(e); err != nil {
			part.leave(&e)
			left = append(left, Left{Part: part.key, Why: err.Error()})
		}
	}
	return e, left
}

// Fitted is the ending as this build writes it, on a run's row or on the
// executor log, and what had to be left out: its prose cut ([Ending.Fit]), no
// session named by an id none has ([Ending.NameableSessions]), an outcome that
// is none of [Outcomes] written as [OutcomeLost], and then [Ending.Held].
func (e Ending) Fitted() (Ending, []Left) {
	e, left := e.Fit().NameableSessions()
	if !e.Outcome.Valid() {
		left = append(left, Left{Part: "outcome", Why: fmt.Sprintf("%q is not one of %s", quoted(string(e.Outcome)),
			words.Or(Outcomes))})
		e.Outcome = OutcomeLost
	}
	e, more := e.Held()
	return e, append(left, more...)
}

// quoted is a value as a refusal quotes it, cut: it may be of any length.
func quoted(value string) string { return textcut.Within(value, WordMaxBytes) }

// within refuses a value past bound, or one that is not UTF-8.
func within(value string, bound int) error {
	switch {
	case len(value) > bound:
		return fmt.Errorf("it is %d bytes and the maximum is %d", len(value), bound)
	case !utf8.ValidString(value):
		return fmt.Errorf("it is not valid UTF-8")
	}
	return nil
}

// checkWord refuses what is no engine word a record holds ([wordWithin]).
func checkWord(word string) error {
	if !wordWithin(word) {
		return fmt.Errorf("%q is not a word of 1 to %d bytes of UTF-8 that JSON writes as itself", quoted(word),
			WordMaxBytes)
	}
	return nil
}

// optionalWord is [checkWord] of a word that may be left empty.
func optionalWord(word string) error {
	if word == "" {
		return nil
	}
	return checkWord(word)
}

// checkPlace refuses a capture's place before the first.
func checkPlace(launch, capture int64) error {
	if launch <= 0 || capture <= 0 {
		return fmt.Errorf("it is placed at (%d, %d), and every capture is placed from (1, 1)", launch, capture)
	}
	return nil
}

// checkDeliveredAlso holds [Ending.DeliveredAlso] to its count and each surface
// to DeliveredTo's rule.
func checkDeliveredAlso(e Ending) error {
	if len(e.DeliveredAlso) >= DeliveredMaxSurfaces {
		return fmt.Errorf("it names %d further surfaces and holds at most %d", len(e.DeliveredAlso),
			DeliveredMaxSurfaces-1)
	}
	for _, surface := range e.DeliveredAlso {
		if err := checkWord(surface); err != nil {
			return err
		}
	}
	return nil
}

// checkUnkept holds [Ending.Unkept] to a capture's place, a loss's word and its
// reason's bound. ONE NAMING NO LOSS IS HELD, read as [LossUnstated].
func checkUnkept(e Ending) error {
	u := e.Unkept
	if u == nil {
		return nil
	}
	if err := checkPlace(u.LaunchSeq, u.CaptureSeq); err != nil {
		return err
	}
	if err := checkWord(string(u.Loss.Stated())); err != nil {
		return fmt.Errorf("its loss: %w", err)
	}
	if err := within(u.Reason, UnkeptReasonMaxBytes); err != nil {
		return fmt.Errorf("its reason: %w", err)
	}
	return nil
}

// checkSpent holds [Ending.SpentSessions] to its count and each to an id and a
// loss inside their bounds. Never cut: a shortened id names another session.
func checkSpent(e Ending) error {
	if len(e.SpentSessions) > SpentMaxSessions {
		return fmt.Errorf("it names %d sessions and holds at most %d", len(e.SpentSessions), SpentMaxSessions)
	}
	for _, spent := range e.SpentSessions {
		if spent.Session == "" {
			return fmt.Errorf("it names a session by no id")
		}
		if err := within(spent.Session, SessionIDMaxBytes); err != nil {
			return fmt.Errorf("a session's id: %w", err)
		}
		if err := checkWord(string(spent.Loss)); err != nil {
			return fmt.Errorf("a session's loss: %w", err)
		}
	}
	return nil
}

// checkNotContinued holds [Ending.NotContinued] to its count and each verdict to
// [NotContinued.Validate].
func checkNotContinued(e Ending) error {
	if len(e.NotContinued) > NotContinuedMaxEntries {
		return fmt.Errorf("it names %d sessions and holds at most %d", len(e.NotContinued), NotContinuedMaxEntries)
	}
	for _, n := range e.NotContinued {
		if err := n.Validate(); err != nil {
			return err
		}
		if err := within(n.Detail, UnkeptReasonMaxBytes); err != nil {
			return fmt.Errorf("a verdict's detail: %w", err)
		}
	}
	return nil
}
