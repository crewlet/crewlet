package sandbox

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

const testCheck = 2 * time.Hour

func holdAt(d time.Duration) coord.StoreNow[coord.InRuns] {
	return coord.StoreNowOn[coord.InRuns](time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(d))
}

var (
	subWork   = HeldWork{ID: "a1", Kind: WorkSubagent, Name: "survey"}
	otherSub  = HeldWork{ID: "a2", Kind: WorkSubagent, Name: "late"}
	shellWork = HeldWork{ID: "s1", Kind: WorkShell, Name: "npm run dev"}
)

// atRest is a box's report with the run uncapped.
func atRest(said int, work ...HeldWork) HoldReport {
	return HoldReport{Work: work, Said: said, StepsLeft: -1}
}

// wantHold is the hold after report, held to the answer expected of it.
func wantHold(t *testing.T, h RunHold, report HoldReport, at time.Duration, do HoldDo, why HoldWhy) (RunHold, HoldAnswer) {
	t.Helper()
	next, got := h.Next(report, testCheck, holdAt(at))
	if got.Do != do || got.Why != why {
		t.Fatalf("the box is told %q (%q), want %q (%q)", got.Do, got.Why, do, why)
	}
	return next, got
}

// AN AGENT THAT SAYS NOTHING IS ASKED TWICE, THEN LOSES NOTHING IT WOULD HAVE
// KEPT: its sub-agents are waited for and its shells end with the run.
func TestAnAgentThatNeverAnswersIsLeftToTheDefaultPolicy(t *testing.T) {
	h, _ := wantHold(t, RunHold{}, atRest(0, subWork, shellWork), 0, HoldSay, WhyUnchosen)
	h, _ = wantHold(t, h, atRest(1, subWork, shellWork), time.Minute, HoldSay, WhyUnchosen)
	h, got := wantHold(t, h, atRest(2, subWork, shellWork), 2*time.Minute, HoldWait, "")
	if got.Wait != testCheck {
		t.Errorf("held for %s, want the check's %s", got.Wait, testCheck)
	}
	h, _ = wantHold(t, h, atRest(2, shellWork), 3*time.Minute, HoldSay, WhyFinished)
	wantHold(t, h, atRest(3, shellWork), 4*time.Minute, HoldStop, WhyDefault)
}

// A HOLD GOES ON ONLY WHILE THE AGENT ANSWERS ITS CHECK.
func TestAHoldEndsAtTheFirstCheckNobodyAnswers(t *testing.T) {
	h := RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(0))
	h, _ = wantHold(t, h, atRest(0, shellWork), time.Minute, HoldWait, "")
	h, _ = wantHold(t, h, atRest(0, shellWork), testCheck-time.Second, HoldWait, "")
	asked, _ := wantHold(t, h, atRest(0, shellWork), testCheck, HoldSay, WhyCheck)

	again := asked.Choose(HoldKeepOpen, nil, 0, holdAt(testCheck+time.Minute))
	again, _ = wantHold(t, again, atRest(1, shellWork), testCheck+time.Minute, HoldWait, "")
	wantHold(t, again, atRest(1, shellWork), 2*testCheck+time.Minute, HoldSay, WhyCheck)

	wantHold(t, asked, atRest(1, shellWork), testCheck+time.Minute, HoldStop, WhyCheck)
}

// THE DEFAULT POLICY'S HOLD IS CHECKED TOO, so a hanging sub-agent of an agent
// that never answers does not hold its run for good.
func TestADefaultHoldIsCheckedToo(t *testing.T) {
	h := RunHold{Unanswered: holdAsks}
	h, _ = wantHold(t, h, atRest(0, subWork), 0, HoldWait, "")
	h, _ = wantHold(t, h, atRest(0, subWork), testCheck, HoldSay, WhyCheck)
	wantHold(t, h, atRest(1, subWork), testCheck+time.Minute, HoldStop, WhyCheck)
}

// A CHOICE MADE BEFORE THE TURN ENDS COSTS NO QUESTION.
func TestAChoiceMadeInTheTurnIsNotAskedFor(t *testing.T) {
	wantHold(t, RunHold{}.Choose(HoldEnd, nil, 0, holdAt(0)), atRest(0, subWork, shellWork), 0, HoldStop, WhyChosen)
	wantHold(t, RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(0)), atRest(0, shellWork), 0, HoldWait, "")
}

// WORK THE AGENT DID NOT NAME DOES NOT HOLD THE RUN.
func TestOnlyTheWorkNamedIsWaitedFor(t *testing.T) {
	h := RunHold{}.Choose(HoldKeepOpen, []string{"a1"}, 0, holdAt(0))
	h, _ = wantHold(t, h, atRest(0, subWork, shellWork), 0, HoldWait, "")
	told := atRest(0, shellWork)
	told.Tells = true
	wantHold(t, h, told, time.Minute, HoldStop, WhyFinished)
}

// A FINISH THE HARNESS KEEPS TO ITSELF IS SAID BY THE ENGINE, before the run
// ends on it, and is said whole again where the box lost the answer.
func TestAFinishNobodyToldTheAgentOfIsSaid(t *testing.T) {
	h := RunHold{}.Choose(HoldKeepOpen, []string{"a1"}, 0, holdAt(0))
	h, _ = wantHold(t, h, atRest(0, subWork, shellWork), 0, HoldWait, "")
	for range 2 {
		var got HoldAnswer
		h, got = wantHold(t, h, atRest(0, shellWork), time.Minute, HoldSay, WhyFinished)
		if got.Said != 1 || !slices.Equal(got.Named, []string{"a1"}) {
			t.Fatalf("note %d says %v finished, want note 1 and a1", got.Said, got.Named)
		}
	}
	wantHold(t, h, atRest(1, shellWork), 2*time.Minute, HoldStop, WhyFinished)
}

// THE LAST FINISH IS SAID TOO, whoever the run was held by: ended on it, the
// run would stop with a result its agent was promised and never read. A harness
// that tells its agent itself leaves nothing to say.
func TestTheLastFinishIsSaidBeforeTheRunEnds(t *testing.T) {
	for name, h := range map[string]RunHold{
		"the agent's choice":   RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(0)),
		"the default policy's": {Unanswered: holdAsks},
	} {
		t.Run(name, func(t *testing.T) {
			held, _ := wantHold(t, h, atRest(0, subWork), 0, HoldWait, "")
			told := atRest(0)
			told.Tells = true
			wantHold(t, held, told, time.Minute, HoldStop, WhyFinished)
			said, got := wantHold(t, held, atRest(0), time.Minute, HoldSay, WhyFinished)
			if !slices.Equal(got.Named, []string{"a1"}) {
				t.Errorf("the note names %v, want a1", got.Named)
			}
			wantHold(t, said, atRest(got.Said), 2*time.Minute, HoldStop, WhyFinished)
		})
	}
}

// WHAT ENDED BEFORE THE AGENT RESTED AND NOBODY TOLD IT OF IS SAID ONCE, by the
// next note, whichever that is, and holds the run open for that one turn alone:
// also where nothing runs and nothing was chosen. Never to an agent that chose to
// end, or that can act on no note; a box that reports none is answered as before.
//
// Mutations, each red: end a run nothing holds without telling it; say it to an
// agent that chose the end, or past its cap; name it in a note of its own alone;
// say again what the last note named; ask about a choice met by it.
func TestWhatEndedUntoldIsSaidOnce(t *testing.T) {
	ended := func(report HoldReport) HoldReport {
		report.Untold = []string{"s9"}
		return report
	}
	h, got := wantHold(t, RunHold{}, ended(atRest(0)), 0, HoldSay, WhyFinished)
	if !slices.Equal(got.Named, []string{"s9"}) || len(got.Untold) != 0 {
		t.Errorf("the note names %v and %v beside it, want s9 once", got.Named, got.Untold)
	}
	h, got = wantHold(t, h, ended(atRest(0)), time.Minute, HoldSay, WhyFinished)
	if got.Said != 1 {
		t.Errorf("a note whose answer was lost is number %d, want 1 again", got.Said)
	}
	wantHold(t, h, atRest(1), 2*time.Minute, HoldStop, WhyFinished)
	wantHold(t, h, ended(atRest(1)), 2*time.Minute, HoldStop, WhyFinished)

	// Beside another note, and then no more.
	h, got = wantHold(t, RunHold{}, ended(atRest(0, shellWork)), 0, HoldSay, WhyUnchosen)
	if !slices.Equal(got.Untold, []string{"s9"}) {
		t.Errorf("the ask tells of %v beside it, want s9", got.Untold)
	}
	wantHold(t, h.Choose(HoldKeepOpen, nil, 0, holdAt(time.Minute)), atRest(1, shellWork), time.Minute, HoldWait, "")

	// Chosen to wait for: told, and the choice is met.
	kept := RunHold{}.Choose(HoldKeepOpen, []string{"s9"}, 0, holdAt(0))
	h, _ = wantHold(t, kept, ended(atRest(0, shellWork)), 0, HoldSay, WhyFinished)
	wantHold(t, h, atRest(1, shellWork), time.Minute, HoldStop, WhyFinished)
	both := RunHold{}.Choose(HoldKeepOpen, []string{"s9", "s1"}, 0, holdAt(0))
	h, _ = wantHold(t, both, ended(atRest(0, shellWork)), 0, HoldSay, WhyFinished)
	wantHold(t, h, atRest(1, shellWork), time.Minute, HoldWait, "")

	wantHold(t, RunHold{}.Choose(HoldEnd, nil, 0, holdAt(0)), ended(atRest(0, shellWork)), 0, HoldStop, WhyChosen)
	for name, spent := range map[string]HoldReport{"past its cap": {StepsLeft: holdAskSteps - 1}, "deaf": {StepsLeft: -1, Deaf: true}} {
		if h, _ = wantHold(t, RunHold{}, ended(spent), 0, HoldStop, WhyFinished); h.Ended != "" {
			t.Errorf("%s: the end of a run nothing held is recorded", name)
		}
	}
}

// AN END IS TOLD AGAIN TO A BOX THAT LOST IT, whatever it reports, and no later
// choice opens the hold anew: the agent it would ask is being stopped. A run's
// `finished` is recorded once something held it; with nothing held it is never
// recorded ([TestARestWithNothingRunningIsAnsweredFromTheHold]).
func TestAnEndIsToldAgain(t *testing.T) {
	for why, start := range map[HoldWhy]RunHold{
		WhyCheck:    {Said: 1, Open: true, Why: WhyCheck},
		WhyChosen:   RunHold{}.Choose(HoldEnd, nil, 0, holdAt(0)),
		WhyDefault:  {Unanswered: holdAsks},
		WhyFinished: RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(0)),
	} {
		report := atRest(1, shellWork)
		if why == WhyFinished {
			report = atRest(1)
		}
		h, _ := wantHold(t, start, report, 0, HoldStop, why)
		h = h.Choose(HoldKeepOpen, nil, 0, holdAt(time.Minute))
		h, _ = wantHold(t, h, atRest(1, subWork), 2*testCheck, HoldStop, why)
		h, _ = wantHold(t, h, HoldReport{Working: true}, 2*testCheck, HoldStop, why)
		if !h.HeldSince.IsZero() || !h.HeardAt.IsZero() {
			t.Errorf("%s: an ended hold is watched or shown again: %+v", why, h)
		}
	}
}

// A NOTE THE AGENT IS NEVER GIVEN DOES NOT HOLD THE RUN FOR GOOD, whichever it
// is: said again while its answer may have been lost, ended after a whole
// interval of it; and at once, as a check, where the box has gone deaf with it.
func TestANoteNobodyTakesIsBounded(t *testing.T) {
	keep := RunHold{}.Choose(HoldKeepOpen, []string{"a1"}, 0, holdAt(0))
	keep, _ = wantHold(t, keep, atRest(0, subWork, shellWork), 0, HoldWait, "")
	for why, c := range map[HoldWhy]struct {
		from   RunHold
		report HoldReport
		at     time.Duration
	}{
		WhyUnchosen: {RunHold{}, atRest(0, shellWork), 0},
		WhyFinished: {keep, atRest(0, shellWork), time.Minute},
		WhyCheck:    {keep, atRest(0, subWork, shellWork), testCheck},
		WhyUnlisted: {RunHold{}.Choose(HoldKeepOpen, []string{"a1"}, 0, holdAt(0)), atRest(0, shellWork), 0},
	} {
		open, _ := wantHold(t, c.from, c.report, c.at, HoldSay, why)
		again, _ := wantHold(t, open, c.report, c.at+testCheck-time.Second, HoldSay, why)
		wantHold(t, again, c.report, c.at+testCheck, HoldStop, WhyCheck)
	}
	asked, _ := wantHold(t, keep, atRest(0, subWork, shellWork), testCheck, HoldSay, WhyCheck)
	deaf := atRest(0, subWork, shellWork)
	deaf.Deaf = true
	wantHold(t, asked, deaf, testCheck+time.Minute, HoldStop, WhyCheck)
}

// AN ID THE BOX DOES NOT LIST ENDS NOTHING: the agent is told, and the run is
// held for all that runs until it says which it meant, whether it answers or
// cannot be asked.
func TestAMistypedIDStopsNothing(t *testing.T) {
	chosen := RunHold{}.Choose(HoldKeepOpen, []string{"a1", "s9"}, 0, holdAt(0))
	h, got := wantHold(t, chosen, atRest(0, subWork, shellWork), 0, HoldSay, WhyUnlisted)
	if !slices.Equal(got.Named, []string{"s9"}) {
		t.Errorf("the note names %v, want s9", got.Named)
	}
	// ASKED AGAIN AS ANY ASK IS, then held to the check, which ends it unanswered.
	h, _ = wantHold(t, h, atRest(1, subWork, shellWork), time.Minute, HoldSay, WhyUnlisted)
	h, _ = wantHold(t, h, atRest(2, subWork, shellWork), 2*time.Minute, HoldWait, "")
	if len(h.HeldFor) != 2 {
		t.Errorf("held for %v, want all that runs", h.HeldFor)
	}
	checked, _ := wantHold(t, h, atRest(2, subWork, shellWork), testCheck, HoldSay, WhyCheck)
	wantHold(t, checked, atRest(3, subWork, shellWork), testCheck+time.Minute, HoldStop, WhyCheck)
	told := atRest(2, shellWork)
	told.Tells = true
	wantHold(t, h, told, 3*time.Minute, HoldWait, "")

	deaf := atRest(0, shellWork)
	deaf.Deaf = true
	wantHold(t, chosen, deaf, 0, HoldWait, "")

	// All of it over by the time the turn ended: told, unless its harness did.
	wantHold(t, chosen, atRest(0), 0, HoldSay, WhyUnlisted)
	over := atRest(0)
	over.Tells = true
	wantHold(t, chosen, over, 0, HoldStop, WhyFinished)
}

// A NOTE SAID AGAIN KEEPS WHAT IT LISTS TOO, the work started since the first among
// it, and still has told what ended in between.
//
// Mutations: cover by the first note alone; wait only for what the last one lists.
func TestAnUnlistedNoteSaidAgainKeepsAllItLists(t *testing.T) {
	h := RunHold{}.Choose(HoldKeepOpen, []string{"s9"}, 0, holdAt(0))
	h, _ = wantHold(t, h, atRest(0, subWork), time.Minute, HoldSay, WhyUnlisted)
	h, _ = wantHold(t, h, atRest(1, shellWork, otherSub), 2*time.Minute, HoldSay, WhyUnlisted)
	h, got := wantHold(t, h, atRest(2, shellWork, otherSub), 3*time.Minute, HoldSay, WhyFinished)
	if !slices.Equal(got.Named, []string{"a1"}) {
		t.Errorf("the agent is told %q ended, want a1", got.Named)
	}
	h, _ = wantHold(t, h, atRest(3, shellWork, otherSub), 4*time.Minute, HoldWait, "")
	if !slices.Equal(h.WaitFor, []string{"s1", "a2"}) {
		t.Errorf("the run waits for %q, want all the last note listed", h.WaitFor)
	}
}

// WORK OF A KIND THIS BUILD DOES NOT KNOW IS WAITED FOR, as a sub-agent is.
func TestUnknownWorkIsWaitedFor(t *testing.T) {
	wantHold(t, RunHold{Unanswered: holdAsks}, atRest(0, HeldWork{ID: "w1", Kind: WorkUnknown}), 0, HoldWait, "")
}

// WORK STARTED AFTER THE CHOICE IS NOT ENDED BY IT.
func TestWorkStartedAfterTheChoiceIsAskedAbout(t *testing.T) {
	h := RunHold{}.Choose(HoldKeepOpen, []string{"s1"}, 0, holdAt(0))
	h, _ = wantHold(t, h, atRest(0, shellWork), 0, HoldWait, "")
	h, _ = wantHold(t, h, atRest(0, shellWork, otherSub), time.Minute, HoldSay, WhyUnchosen)
	h, _ = wantHold(t, h, atRest(1, shellWork, otherSub), 2*time.Minute, HoldSay, WhyUnchosen)
	told := atRest(2, otherSub)
	told.Tells = true
	wantHold(t, h, told, 3*time.Minute, HoldWait, "")
}

// A CHOICE COVERS WHAT ITS AGENT COULD CHOOSE FOR: the work of the choosing turn, the
// piece started after the choice among it, and never that of a turn the harness opened
// itself before its box first reported at rest. Whatever was chosen, such work is asked
// about, and where nobody can be asked it is left to the default policy.
func TestAChoiceDoesNotCoverALaterTurnsWork(t *testing.T) {
	const chosen, reported = time.Minute, 2 * time.Minute
	before, after := reported-chosen+time.Second, reported-chosen-time.Second // the opening, before the choice and after it
	dated := func(work []HeldWork, ages ...time.Duration) HoldReport {
		r := atRest(0, work...)
		r.TurnAges = map[string]time.Duration{}
		for i, age := range ages {
			r.TurnAges[work[i].ID] = age
		}
		return r
	}
	both, shells := []HeldWork{subWork, otherSub}, []HeldWork{shellWork, {ID: "s2", Kind: WorkShell, Name: "npm test"}}
	for name, tc := range map[string]struct {
		choice  HoldChoice
		waitFor []string
		report  HoldReport
		do      HoldDo
		why     HoldWhy
		covers  []string
	}{
		"the choosing turn's, kept":              {HoldKeepOpen, nil, dated(both, before, before), HoldWait, "", []string{"a1", "a2"}},
		"the choosing turn's, ended":             {HoldEnd, nil, dated(both, before, before), HoldStop, WhyChosen, []string{"a1", "a2"}},
		"a later turn's beside it, kept":         {HoldKeepOpen, nil, dated(both, before, after), HoldSay, WhyUnchosen, []string{"a1"}},
		"a later turn's beside it, ended":        {HoldEnd, nil, dated(both, before, after), HoldSay, WhyUnchosen, []string{"a1"}},
		"a later turn's alone, ended":            {HoldEnd, nil, dated(both[1:], after), HoldSay, WhyUnchosen, []string{}},
		"a later turn's beside the one named":    {HoldKeepOpen, []string{"a1"}, dated(both, before, after), HoldSay, WhyUnchosen, []string{"a1"}},
		"named, whatever turn it is dated by":    {HoldKeepOpen, []string{"a1", "a2"}, dated(both, before, after), HoldWait, "", []string{"a1", "a2"}},
		"one whose turn opened just now":         {HoldKeepOpen, nil, dated(both, before, 0), HoldSay, WhyUnchosen, []string{"a1"}},
		"none dated, as an older box reports it": {HoldEnd, nil, atRest(0, both...), HoldStop, WhyChosen, []string{"a1", "a2"}},
		"one not dated beside one that is":       {HoldEnd, nil, dated(both, before), HoldStop, WhyChosen, []string{"a1", "a2"}},
		"a later shell, with nobody to ask": {HoldKeepOpen, nil, func() HoldReport { r := dated(shells, before, after); r.Deaf = true; return r }(),
			HoldWait, "", []string{"s1"}},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := wantHold(t, RunHold{}.Choose(tc.choice, tc.waitFor, 0, holdAt(chosen)), tc.report, reported, tc.do, tc.why)
			if !slices.Equal(h.Covers, tc.covers) {
				t.Errorf("the choice covers %q, want %q", h.Covers, tc.covers)
			}
			if slices.Contains(h.WaitFor, "s2") {
				t.Errorf("the run waits for %q, a later turn's shell nobody chose for among it", h.WaitFor)
			}
		})
	}
}

// NOR WHERE WHAT THE AGENT NAMED HAD ENDED BY ITS FIRST REPORT, the choice then being for
// the rest of what it knew of.
func TestAChoiceWhoseNamedWorkEndedCoversNoLaterTurnsWork(t *testing.T) {
	report := atRest(0, subWork, otherSub)
	report.Untold = []string{"s1"}
	report.TurnAges = map[string]time.Duration{"a1": 90 * time.Second, "a2": 30 * time.Second}
	h, _ := RunHold{}.Choose(HoldKeepOpen, []string{"s1"}, 0, holdAt(time.Minute)).Next(report, testCheck, holdAt(2*time.Minute))
	if !h.Covered || !slices.Equal(h.Covers, []string{"a1"}) {
		t.Errorf("the choice covers %q, want what its own turn started", h.Covers)
	}
}

// A PERSON'S ANSWER GIVEN BEFORE THE CHOICE COVERED ANYTHING OPENS A LATER TURN: what the
// agent starts in it is asked about, and what the choice was made for is not.
func TestTheTurnOfAPersonsAnswerIsPastAnEarlierChoice(t *testing.T) {
	h := RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(time.Minute))
	h.Answered = true
	first := atRest(0, subWork)
	first.TurnAges = map[string]time.Duration{"a1": 90 * time.Second}
	h, _ = wantHold(t, h, first, 2*time.Minute, HoldSay, WhyAnswered)
	next := atRest(h.Said, subWork, otherSub)
	next.TurnAges = map[string]time.Duration{"a1": 210 * time.Second, "a2": time.Minute}
	h, _ = wantHold(t, h, next, 4*time.Minute, HoldSay, WhyUnchosen)
	if !slices.Equal(h.Covers, []string{"a1"}) {
		t.Errorf("the choice covers %q, want what its own turn started", h.Covers)
	}
}

// A CHOICE COVERS A LATER TURN'S WORK ONCE IT IS MADE AFTER IT, so the agent asked about
// it is asked once.
func TestAChoiceMadeForALaterTurnsWorkIsItsLast(t *testing.T) {
	report := atRest(0, subWork, otherSub)
	report.TurnAges = map[string]time.Duration{"a1": 10 * time.Minute, "a2": time.Second}
	h, _ := wantHold(t, RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(time.Minute)), report, 2*time.Minute, HoldSay, WhyUnchosen)
	h = h.Choose(HoldEnd, nil, 0, holdAt(3*time.Minute))
	report.Said, report.TurnAges = 1, map[string]time.Duration{"a1": 12 * time.Minute, "a2": 2*time.Minute + time.Second}
	wantHold(t, h, report, 4*time.Minute, HoldStop, WhyChosen)
}

// THE INTERVAL BEGINS WITH THE CHOICE AND STAYS THERE UNTIL THE CHOICE COVERS ITS WORK,
// whatever its box reports and is told before: it is the instant a turn is judged by.
//
// Mutation: begin the interval again with a note, or as the agent works.
func TestNothingMovesAChoicesInstantBeforeItCoversItsWork(t *testing.T) {
	h := RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(time.Minute))
	h.Answered = true
	chosen, working := h.Since, atRest(0, subWork)
	working.Working = true
	for i, step := range []struct {
		report HoldReport
		do     HoldDo
		why    HoldWhy
	}{
		{working, HoldWait, ""},
		{atRest(0, subWork), HoldSay, WhyAnswered}, // the person's answer, given before anything is covered
		{atRest(0, subWork), HoldSay, WhyAnswered}, // and given again, lost
		{working, HoldWait, ""},
	} {
		h, _ = wantHold(t, h, step.report, time.Duration(i+2)*time.Minute, step.do, step.why)
		if h.Covered || !h.Since.Equal(chosen) {
			t.Fatalf("after step %d the choice covers its work %v and stands since %v, want since %v and nothing covered", i, h.Covered, h.Since, chosen)
		}
	}
	last := atRest(1, subWork, otherSub)
	last.TurnAges = map[string]time.Duration{"a1": 5*time.Minute + time.Second, "a2": 5*time.Minute - time.Second}
	h, _ = wantHold(t, h, last, 6*time.Minute, HoldSay, WhyUnchosen)
	if !slices.Equal(h.Covers, []string{"a1"}) {
		t.Errorf("the choice covers %q, want what its own turn started", h.Covers)
	}
}

// AN AGENT IS ASKED ONLY WHERE IT CAN ANSWER: with the cap nearly spent, or a
// box that cannot speak to it at rest, the default policy applies and the
// check ends the hold.
func TestAnAgentThatCannotAnswerIsNotAsked(t *testing.T) {
	for name, change := range map[string]func(*HoldReport){
		"one step left": func(r *HoldReport) { r.StepsLeft = 1 },
		"a deaf box":    func(r *HoldReport) { r.Deaf = true },
	} {
		t.Run(name, func(t *testing.T) {
			sub, shell := atRest(0, subWork), atRest(0, shellWork)
			change(&sub)
			change(&shell)
			wantHold(t, RunHold{}, shell, 0, HoldStop, WhyDefault)
			h, _ := wantHold(t, RunHold{}, sub, 0, HoldWait, "")
			wantHold(t, h, sub, testCheck, HoldStop, WhyCheck)
		})
	}
}

// A SPENT CAP WAITS FOR NO SUB-AGENT: its next request would take the run past the
// cap, which fails it whatever its agent answered, so the run ends as its agent rests,
// a shell it keeps beside it too. With a step left it is waited for, and with none a
// shell alone still is, unless its end wakes a sub-agent. Ended while one could still
// ask a model, for whatever reason, the run is let two requests past its cap for each;
// and two while it waits at a spent cap, and ever after, for one its box did not list.
//
// Mutations, each red: wait with none left; end with one left, with no cap, or in a turn;
// end the shell alone; wait for a shell that wakes one, a kind this build does not know,
// or a shell with a sub-agent the choice left out; say anything but a person's question
// where one waits; let requests through for this end alone, for shells, or for a run held
// with a step left; let none through one that waits, or once its shell is over.
func TestASpentCapWaitsForNoSubAgent(t *testing.T) {
	t.Parallel()
	unknown := HeldWork{ID: "w1", Kind: WorkUnknown}
	unasked := RunHold{Unanswered: holdAsks}
	kept := RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(0))
	for name, c := range map[string]struct {
		hold    RunHold
		report  HoldReport
		do      HoldDo
		why     HoldWhy
		asking  int
		waiting int
	}{
		"none left":     {report: HoldReport{Work: []HeldWork{subWork}}, do: HoldStop, why: WhySpent, asking: 1},
		"one left":      {report: HoldReport{Work: []HeldWork{subWork}, StepsLeft: 1}, do: HoldWait, waiting: 1},
		"no cap":        {hold: unasked, report: atRest(0, subWork), do: HoldWait, waiting: 1},
		"in its turn":   {report: HoldReport{Work: []HeldWork{subWork}, Working: true}, do: HoldWait},
		"kept, a shell": {hold: kept, report: HoldReport{Work: []HeldWork{shellWork}}, do: HoldWait, asking: 1, waiting: 1},
		"kept, both":    {hold: kept, report: HoldReport{Work: []HeldWork{shellWork, subWork}}, do: HoldStop, why: WhySpent, asking: 1},
		"kept, a shell that wakes one": {hold: kept, report: HoldReport{Work: []HeldWork{shellWork},
			Wakes: map[string]bool{"s1": true}}, do: HoldStop, why: WhySpent, asking: 1},
		"kept, one left beside such a shell": {hold: kept, report: HoldReport{Work: []HeldWork{shellWork},
			Wakes: map[string]bool{"s1": true}, StepsLeft: 1}, do: HoldWait, waiting: 1},
		"of a kind not known": {report: HoldReport{Work: []HeldWork{unknown}}, do: HoldStop, why: WhySpent, asking: 1},
		"the shell alone chosen": {hold: RunHold{}.Choose(HoldKeepOpen, []string{"s1"}, 0, holdAt(0)),
			report: HoldReport{Work: []HeldWork{shellWork, subWork, otherSub}}, do: HoldStop, why: WhySpent, asking: 2},
		"a person asked": {hold: PendingRun{LaunchID: "job", Hold: &RunHold{Launch: "job"}, Question: "which branch?"}.JobHold(),
			report: HoldReport{Work: []HeldWork{subWork}}, do: HoldStop, why: WhyAsked, asking: 1},
		"the end chosen": {hold: RunHold{}.Choose(HoldEnd, nil, 0, holdAt(0)), report: atRest(0, subWork, shellWork),
			do: HoldStop, why: WhyChosen, asking: 1},
		"shells alone": {report: HoldReport{Work: []HeldWork{shellWork}}, do: HoldStop, why: WhyDefault},
	} {
		h, _ := wantHold(t, c.hold, c.report, time.Minute, c.do, c.why)
		if h.Ended != c.why || h.Stragglers != c.asking || h.Straggling() != 2*c.asking || len(h.HeldFor) != c.waiting {
			t.Errorf("%s: the row says %+v, %d requests let past the cap; want its end %q with %d still asking, held for %d",
				name, h, h.Straggling(), c.why, c.asking, c.waiting)
		}
		if again, _ := h.Next(atRest(0), testCheck, holdAt(2*time.Minute)); c.do == HoldStop && !reflect.DeepEqual(again, h) {
			t.Errorf("%s: a report after its end leaves the row %+v, want %+v", name, again, h)
		}
	}
	waited, _ := wantHold(t, kept, HoldReport{Work: []HeldWork{shellWork}}, time.Minute, HoldWait, "")
	if h, _ := wantHold(t, waited, HoldReport{}, 2*time.Minute, HoldStop, WhyFinished); h.Straggling() != 2 {
		t.Errorf("its shell over, a run that waited at its spent cap is let %d requests past it, want 2", h.Straggling())
	}
}

// THE AGENT'S OWN WAIT SHORTENS THE CHECK AND NEVER PUTS IT OFF.
func TestAnAgentsOwnWaitNeverPutsTheCheckOff(t *testing.T) {
	for own, due := range map[time.Duration]time.Duration{10 * time.Minute: 10 * time.Minute, 5 * time.Hour: testCheck} {
		h := RunHold{}.Choose(HoldKeepOpen, nil, own, holdAt(0))
		h, _ = wantHold(t, h, atRest(0, shellWork), due-time.Second, HoldWait, "")
		wantHold(t, h, atRest(0, shellWork), due, HoldSay, WhyCheck)
	}
}

// AN AGENT THAT ANSWERED IS ASKED ABOUT NEW WORK AFRESH, however many earlier
// asks it let pass.
func TestAChoiceClearsTheAsksBeforeIt(t *testing.T) {
	h, _ := wantHold(t, RunHold{}, atRest(0, subWork), 0, HoldSay, WhyUnchosen)
	h, _ = wantHold(t, h, atRest(1, subWork), time.Minute, HoldSay, WhyUnchosen)
	h, _ = wantHold(t, h, atRest(2, subWork), 0, HoldWait, "")
	h, _ = wantHold(t, h, atRest(2, subWork), testCheck, HoldSay, WhyCheck)
	h = h.Choose(HoldKeepOpen, nil, 0, holdAt(testCheck))
	h, _ = wantHold(t, h, atRest(3, subWork), testCheck, HoldWait, "")
	wantHold(t, h, atRest(3, subWork, shellWork), testCheck+time.Minute, HoldSay, WhyUnchosen)
}

// WHAT A HELD RUN SHOWS: the work it waits for alone, since the hold began
// however often the agent is asked again, when it is asked next, and whose
// choice it is; and nothing once the run ends.
func TestAHeldRunShowsWhatItWaitsFor(t *testing.T) {
	shown := func(h RunHold, since, next time.Duration, by HoldBy, work ...HeldWork) {
		t.Helper()
		if !h.HeldSince.Equal(coord.StoredOn[coord.InRuns](holdAt(since).Shown())) ||
			!h.NextCheckAt.Equal(coord.StoredOn[coord.InRuns](holdAt(next).Shown())) ||
			h.HoldBy != by || !slices.Equal(h.HeldFor, work) {
			t.Errorf("shown since %s, next at %s, by %q, for %v", h.HeldSince, h.NextCheckAt, h.HoldBy, h.HeldFor)
		}
	}
	h := RunHold{}.Choose(HoldKeepOpen, []string{"a1"}, 10*time.Minute, holdAt(0))
	h, _ = wantHold(t, h, atRest(0, subWork, shellWork), 0, HoldWait, "")
	shown(h, 0, 10*time.Minute, HeldByAgent, subWork)
	h, _ = wantHold(t, h, atRest(0, subWork, shellWork), 10*time.Minute, HoldSay, WhyCheck)
	h = h.Choose(HoldKeepOpen, []string{"a1"}, 0, holdAt(11*time.Minute))
	h, _ = wantHold(t, h, atRest(1, subWork, shellWork), 12*time.Minute, HoldWait, "")
	shown(h, 0, 11*time.Minute+testCheck, HeldByAgent, subWork)
	h, _ = wantHold(t, h.Choose(HoldEnd, nil, 0, holdAt(13*time.Minute)), atRest(1, subWork), 13*time.Minute, HoldStop, WhyChosen)
	if !h.HeldSince.IsZero() || !h.NextCheckAt.IsZero() || h.HeldFor != nil || h.HoldBy != "" {
		t.Errorf("an ended hold still shows %+v", h)
	}

	many := make([]HeldWork, MaxShellsNamed+3)
	for i := range many {
		many[i] = HeldWork{ID: string(rune('A' + i)), Kind: WorkSubagent, Name: "watch\nthe rest"}
	}
	h, _ = wantHold(t, RunHold{Unanswered: holdAsks}, atRest(0, many...), 0, HoldWait, "")
	if h.HoldBy != HeldByDefault || len(h.HeldFor) != MaxShellsNamed || h.HeldForMore != 3 || h.HeldFor[0].Name != "watch…" {
		t.Errorf("held by %q for %+v and %d more, want the default policy, the bound, one line each and 3", h.HoldBy, h.HeldFor, h.HeldForMore)
	}
}

// PAST WHAT A HOLD KEEPS, A SHELL IS LEFT OUT BEFORE A SUB-AGENT, which the run
// would otherwise end under.
func TestAHoldKeepsSubagentsAheadOfShells(t *testing.T) {
	var work []HeldWork
	for i := range MaxHeldWork {
		work = append(work, HeldWork{ID: "s" + strconv.Itoa(i), Kind: WorkShell})
	}
	h, _ := wantHold(t, RunHold{Unanswered: holdAsks}, atRest(0, append(work, subWork)...), 0, HoldWait, "")
	if !slices.Equal(h.HeldFor, []HeldWork{subWork}) {
		t.Errorf("held for %v, want the sub-agent", h.HeldFor)
	}
}

// AN ID IS ONE AN AGENT CAN REPEAT and the row writes as it is.
func TestAWorkIDIsPlainAndBounded(t *testing.T) {
	for id, want := range map[string]bool{"31e49642-f239-428b-928a-fa225c33d247/task-2": true, "bash_1": true, "": false,
		"a b": false, "a<": false, "é": false, strings.Repeat("x", MaxWorkIDBytes): true, strings.Repeat("x", MaxWorkIDBytes+1): false} {
		if got := ValidWorkID(id); got != want {
			t.Errorf("ValidWorkID(%q) = %v", id, got)
		}
	}
}

// A REST WITH NOTHING RUNNING OF A RUN NOTHING HELD IS ANSWERED AND LEFT: told it
// is over, or to end for a person's question, but recorded only for the question,
// so work a later turn of the job starts is judged afresh, not ended at once.
//
// Mutations: record the end; answer a run that asked a person as finished; leave
// a run once held open unjudged.
func TestARestWithNothingRunningIsAnsweredFromTheHold(t *testing.T) {
	t.Parallel()
	idle, _ := wantHold(t, RunHold{}, atRest(0), 0, HoldStop, WhyFinished)
	if !reflect.DeepEqual(idle, RunHold{}) {
		t.Fatalf("a rest with nothing running left the hold %+v, want it as it was", idle)
	}
	wantHold(t, idle, atRest(0, subWork), time.Minute, HoldSay, WhyUnchosen)
	asked := PendingRun{LaunchID: "job", Hold: &RunHold{Launch: "job"}, Question: "which branch?"}.JobHold()
	if ended, _ := wantHold(t, asked, atRest(0), 0, HoldStop, WhyAsked); ended.Ended != WhyAsked {
		t.Errorf("a run that asked a person is left %+v, want its end recorded", ended)
	}
	kept := RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(0))
	if ended, _ := wantHold(t, kept, atRest(0), time.Minute, HoldStop, WhyFinished); ended.Ended != WhyFinished {
		t.Errorf("a run held open is left %+v at its end, want the end recorded", ended)
	}
}

// A PERSON'S QUESTION KEEPS THE HOLD: put to them while the run holds, it
// leaves the hold to go on as it would, over a choice to keep it open, a
// sub-agent at work or a note unanswered, and a choice made after it stands;
// the first report at rest with nothing running ends the run, which parks on it
// (ADR-0213). A run parked on a call of its own waits for its sub-agents, for a
// check at most, asked and told nothing: nobody waits on that, and its agent
// had no warning.
//
// Mutations, each red: end the hold for the question over running work; end a
// working turn; refuse a choice after it; hold on with nothing running; end one
// parked on its own call at once, or ask it.
func TestAPersonsQuestionKeepsTheHold(t *testing.T) {
	t.Parallel()
	kept := RunHold{}.Choose(HoldKeepOpen, nil, 0, holdAt(0))
	noted, _ := wantHold(t, RunHold{}, atRest(0, subWork, shellWork), 0, HoldSay, WhyUnchosen)
	row := func(h RunHold, calls ...CallWait) RunHold {
		h.Launch = "job"
		return PendingRun{LaunchID: "job", Hold: &h, Question: "which branch?", ParkedCalls: calls}.JobHold()
	}
	for name, h := range map[string]RunHold{"never held": {}, "kept open": kept, "with a note open": noted} {
		asked, _ := wantHold(t, row(h), HoldReport{Working: true, Work: []HeldWork{subWork}}, time.Minute, HoldWait, "")
		held, word := asked.Next(atRest(0, subWork, shellWork), testCheck, holdAt(2*time.Minute))
		if word.Do == HoldStop || held.Ended != "" {
			t.Errorf("%s: with work running the question was answered %+v, the row %+v; want the hold on", name, word, held)
		}
		ended, _ := wantHold(t, held, atRest(0), 3*time.Minute, HoldStop, WhyAsked)
		if ended.Ended != WhyAsked || len(ended.HeldFor) != 0 {
			t.Errorf("%s: the row says %+v, want it ended and held for nothing", name, ended)
		}
		own := row(h, CallWait{Tool: "run_report", Ask: true})
		own, _ = wantHold(t, own, atRest(0, subWork, shellWork), time.Minute, HoldWait, "")
		if len(own.HeldFor) != 1 || own.HeldFor[0] != subWork || own.HoldBy != HeldByDefault {
			t.Errorf("%s: parked on its own call it is held for %v by %q, want its sub-agent by default", name, own.HeldFor, own.HoldBy)
		}
		wantHold(t, own, atRest(0, shellWork), 2*time.Minute, HoldStop, WhyDefault)
		wantHold(t, own, atRest(0, subWork), time.Minute+testCheck, HoldStop, WhyCheck)
	}
	if h := row(RunHold{}).Choose(HoldKeepOpen, nil, 0, holdAt(0)); h.Choice != HoldKeepOpen || !h.Asked() {
		t.Errorf("a choice after a person's question is kept as %+v, want it standing", h)
	}
	if h := row(RunHold{}, CallWait{Tool: "run_report", Ask: true}).Choose(HoldKeepOpen, nil, 0, holdAt(0)); h.Choice != "" {
		t.Errorf("a choice parked on its own call is kept as %+v, want it refused", h)
	}
}
