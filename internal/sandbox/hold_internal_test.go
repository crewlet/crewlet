package sandbox

import (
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
	return HoldReport{Work: work, Said: said, RequestsLeft: -1}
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
	wantHold(t, h, atRest(2, shellWork), 3*time.Minute, HoldStop, WhyDefault)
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
		if got.Said != 1 || !slices.Equal(got.Finished, []string{"a1"}) {
			t.Fatalf("note %d says %v finished, want note 1 and a1", got.Said, got.Finished)
		}
	}
	wantHold(t, h, atRest(1, shellWork), 2*time.Minute, HoldStop, WhyFinished)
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

// AN AGENT IS ASKED ONLY WHERE IT CAN ANSWER: with the cap nearly spent, or a
// box that cannot speak to it at rest, the default policy applies and the
// check ends the hold.
func TestAnAgentThatCannotAnswerIsNotAsked(t *testing.T) {
	for name, change := range map[string]func(*HoldReport){
		"one request left": func(r *HoldReport) { r.RequestsLeft = 1 },
		"a deaf box":       func(r *HoldReport) { r.Deaf = true },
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
