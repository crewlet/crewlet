package advisor

import (
	"cmp"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
)

// THE ADVISOR'S MODEL LOOKS INTO A FINDING THAT OFFERS NO CHANGE OF ITS OWN, by itself and
// soon after it opened, so whoever opens it finds the cause there, or finds that it ended it:
// a few requests that stop nothing are its to send ([Act], ADR-3361). A fault says itself in
// many findings over many hours, so what is looked into, and how often, is decided here off
// the findings and the looks the log keeps, and never by how loud the fault is.

// When a finding is looked into, and how often.
const (
	// LookAfter is how long a finding stands before it is looked into: a fault that passes
	// by itself costs nothing. One that blocks the company is looked into at once.
	LookAfter = 30 * time.Minute
	// LookStands is how long a look answers for its finding: one that closes and opens
	// again within it opens with that look. A week, so a condition that comes and goes
	// costs one look in it.
	LookStands = 7 * 24 * time.Hour
	// MaxLookedInto is how many findings one look takes: those that began together most
	// often have one cause, and the same reads show it.
	MaxLookedInto = 5
	// LooksADay bounds the looks of any 24 hours that cost anything, and LooksKept is how
	// many of them only a finding that blocks the company may start: at a deep run's
	// quarter each they come to one and a half deep runs at the most.
	LooksADay = 6
	LooksKept = 2
	// LookRetry is how long after a look that ended without its answers the next one
	// starts: whoever serves the model is most often back within the hour.
	LookRetry = time.Hour
	// LookTries is how many such looks may have been paid for before their finding is said
	// to be unclear instead.
	LookTries = 3
	// MaxFixes is how many looks in a row may say they ended one finding by themselves: a
	// second may have found what the first missed, and one that came back twice is not ended
	// by trying again, so a person is told what causes it instead.
	MaxFixes = 2
)

// LookOutcome is what a look into a finding came to.
type LookOutcome string

// The outcomes.
const (
	// LookFixed is something the Advisor did by itself during the look, which it says ended
	// it (ADR-3361). THE ENGINE CHECKS THAT, as it checks what a person applied: the finding
	// is applied until the check, and open again where it still stands.
	LookFixed LookOutcome = "fixed"
	// LookSetting is a setting that clears it, of the company's or of a node's own file.
	LookSetting LookOutcome = "setting"
	// LookByHand is something a person does that no setting does: a login, a disk,
	// another system.
	LookByHand LookOutcome = "by_hand"
	// LookPassed is a fault that has passed, with nothing left to do.
	LookPassed LookOutcome = "passed"
	// LookBug is a bug in Crewlet, which no setting clears.
	LookBug LookOutcome = "bug"
	// LookUnclear is a cause it did not find.
	LookUnclear LookOutcome = "unclear"
)

// LookOutcomes is every outcome.
func LookOutcomes() []LookOutcome {
	return []LookOutcome{LookFixed, LookSetting, LookByHand, LookPassed, LookBug, LookUnclear}
}

// Valid reports whether o is one of the outcomes.
func (o LookOutcome) Valid() bool { return slices.Contains(LookOutcomes(), o) }

// Lookable is a finding as the model that looks into it is handed it: what an explanation
// may cite, what it is about, what the Advisor offers for it, and since when it stands.
// Source is whose words it holds, and Before the last look into it, nil where there was none:
// for the engine alone, since a look's words are a model's.
type Lookable struct {
	Explainable
	Source  Source    `json:"-"`
	Before  *PastLook `json:"-"`
	Subject Subject   `json:"subject"`
	Offered string    `json:"offered"`
	Since   time.Time `json:"open_since"`
}

// MayBeFixed reports whether a look into f may say that it ended it: not once [MaxFixes] in a
// row have, and it came back after each.
func (f Lookable) MayBeFixed() bool { return f.Before == nil || f.Before.Fixes < MaxFixes }

// Looked is what a look into one finding came to, as its record keeps it.
type Looked struct {
	ID, Key, VerdictDigest string
	// Run is the look, and Severity the finding's as it was looked into.
	Run      string
	Severity Severity
	Outcome  LookOutcome
	// Cause is what causes it and Advice what to do about it, in the model's words as far
	// as [Shown.Check] let them through, "" where they said nothing it could keep.
	Cause, Advice string
	// Read is what the look read, in the engine's words.
	Read []string
	// Fixes is how many looks in a row said they ended it, this one the last: 0 for any
	// outcome but [LookFixed], and EffectDueAt when the engine checks that it did, set where
	// the look is kept.
	Fixes       int
	EffectDueAt fleettime.Deadline
}

// Act is one request the Advisor sends by itself for a finding, as the finding keeps it: written
// before it is sent, so that nothing it did goes untold, and again once it was answered.
type Act struct {
	// Run is the look that sends it, and N which of that look's requests it is, from 1.
	Run string
	N   int
	// Did is what it does, in the engine's words ("Tried again what is down of tool server
	// linear"), and Method and Path the request.
	Did, Method, Path string
	// Status is what it was answered, 0 until then, and Code the error's own name where it was
	// refused, or [ActUnanswered] or [ActNotSent] where nothing answered it.
	Status int
	Code   string
}

// The codes of an act nothing answered.
const (
	// ActUnanswered is one that was sent: whether it was done is not known.
	ActUnanswered = "unanswered"
	// ActNotSent is one that never was, since another finding it was for could not be told.
	ActNotSent = "not_sent"
)

// Answered reports whether a says how it ended.
func (a Act) Answered() bool { return a.Status != 0 || a.Code != "" }

// Taken reports whether the route said yes to it.
func (a Act) Taken() bool { return a.Status/100 == 2 }

// Unclear is f looked into with no cause to give, by its own reading of read.
func (f Lookable) Unclear(read []string) Looked {
	return Looked{ID: f.ID, Key: f.Key, VerdictDigest: f.VerdictDigest, Severity: f.Severity,
		Outcome: LookUnclear, Read: read}
}

// PastLook is the last look into a finding, or into the episode before it.
type PastLook struct {
	Severity Severity
	Outcome  LookOutcome
	Cause    string
	Advice   string
	// Fixes is how many in a row, this one the last, said they ended it.
	Fixes int
	// At is when the log took it.
	At time.Time
}

// LookRun is one look as the log keeps it: the findings it was begun for, and when the log
// took its beginning and its end, Ended zero while nothing has ended it.
type LookRun struct {
	ID           string
	Findings     []string
	Began, Ended time.Time
	// Failed reports that it ended without its answers, and Spent that it cost anything, or
	// that nobody knows it did not: its holder stopped during it.
	Failed, Spent bool
}

// LookPlan is what the looks are to do next.
type LookPlan struct {
	// Into are the findings the next look takes together, none where none may start.
	Into []Lookable
	// GivenUp are those [LookTries] looks were paid for without an answer, each unclear by the
	// last of them.
	GivenUp []Looked
}

// PlanLooks is what to look into at at, by the findings that are stored and the looks so
// far. at is the earliest the fleet's time can be, so nothing is looked into early and no
// day holds more looks than its bound.
func PlanLooks(stored []Stored, looks []LookRun, at time.Time) LookPlan {
	var plan LookPlan
	var due []Stored
	for _, s := range slices.SortedStableFunc(slices.Values(stored), gravest) {
		if !lookDue(s, at) {
			continue
		}
		failed, last := failedLooks(s, looks)
		if failed < LookTries {
			due = append(due, s)
			continue
		}
		givenUp := lookable(s).Unclear(nil)
		givenUp.Run = last
		plan.GivenUp = append(plan.GivenUp, givenUp)
	}
	room := LooksADay
	for _, l := range looks {
		if l.Ended.IsZero() || l.Failed && at.Sub(l.Ended) < LookRetry {
			return plan
		}
		if l.Spent && at.Sub(l.Began) < 24*time.Hour {
			room--
		}
	}
	if len(due) > 0 && due[0].Observation.Finding.Severity != SeverityBlocks {
		room -= LooksKept
	}
	if room <= 0 {
		return plan
	}
	for _, s := range due[:min(len(due), MaxLookedInto)] {
		plan.Into = append(plan.Into, lookable(s))
	}
	return plan
}

// lookDue reports whether s is to be looked into: open and left alone by nobody, the
// owner's, offering no change, standing long enough, and not looked into yet, graver than
// it was then, or back after a look said it had ended it. ONE A LOOK ENDED IS OPEN ONLY WHERE
// IT CAME BACK: it was applied from that look on, and is open since the engine's own check
// found it still standing, or as a new episode.
func lookDue(s Stored, at time.Time) bool {
	f := s.Observation.Finding
	switch {
	case s.State != StateOpen || s.SnoozedUntil.After(at) || f.Actor != ActorOwner || f.Fix.Kind != FixAskCrewlet:
		return false
	case s.Look != nil && s.Look.Outcome != LookFixed && f.Severity.rank() >= s.Look.Severity.rank():
		return false
	}
	return f.Severity == SeverityBlocks || at.Sub(s.OpenedAt) >= LookAfter
}

// failedLooks counts the looks into s that were paid for and answered nothing since it was
// last looked into, and names the last of them.
func failedLooks(s Stored, looks []LookRun) (n int, last string) {
	var began time.Time
	for _, l := range looks {
		if !l.Failed || !l.Spent || !slices.Contains(l.Findings, s.ID) || s.Look != nil && !l.Began.After(s.Look.At) {
			continue
		}
		if n++; last == "" || l.Began.After(began) {
			last, began = l.ID, l.Began
		}
	}
	return n, last
}

// gravest orders findings by what they cost, the longest open first among those that cost
// the same.
func gravest(a, b Stored) int {
	return cmp.Or(cmp.Compare(a.Observation.Finding.Severity.rank(), b.Observation.Finding.Severity.rank()),
		a.OpenedAt.Compare(b.OpenedAt), cmp.Compare(a.ID, b.ID))
}

// lookable is s as the model is handed it.
func lookable(s Stored) Lookable {
	f := s.Observation.Finding
	return Lookable{Explainable: explainable(s), Source: f.Source, Before: s.Look, Subject: f.Subject,
		Offered: f.Fix.Sentence, Since: s.OpenedAt.UTC()}
}

// EffectDueOn is when a look that says it ended f is checked, on fleet: as long after as any
// other change to a finding of its class is.
func (f Lookable) EffectDueOn(fleet fleettime.Clock) fleettime.Deadline {
	return EffectDueOn(fleet, Finding{Class: f.Class, Source: f.Source})
}
