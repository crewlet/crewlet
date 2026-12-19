package sandboxtest

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// runHoldCases are the cases of a run held open by what its agent left running
// ([sandbox.PendingStore.StepHold]), in the shape [Run] drives.
var runHoldCases = []struct {
	name string
	fn   func(*testing.T, sandbox.PendingStore)
}{
	{"AJobsHoldIsKept", testAJobsHoldIsKept},
	{"AStepThatChangesNothingWritesNothing", testAStepThatChangesNothingWritesNothing},
	{"OnlyTheRunningJobsHoldMoves", testOnlyTheRunningJobsHoldMoves},
	{"TheNextJobOpensWithNoHold", testTheNextJobOpensWithNoHold},
	{"AQuestionIsItsJobsAlone", testAQuestionIsItsJobsAlone},
}

// heldReport is a box's word that a sub-agent of its run still works.
func heldReport() sandbox.HoldReport {
	return sandbox.HoldReport{RequestsLeft: -1, Work: []sandbox.HeldWork{
		{ID: "a1", Kind: sandbox.WorkSubagent, Name: "survey the code"}}}
}

// keepOpen steps a hold through the agent's choice to keep its run open and the
// box's report that follows it.
func keepOpen(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
	h, _ = h.Choose(sandbox.HoldKeepOpen, nil, 0, now).Next(heldReport(), time.Hour, now)
	return h
}

func testAJobsHoldIsKept(t *testing.T, s sandbox.PendingStore) {
	// WHAT A PERSON IS SHOWN AND WHAT THE NEXT ANSWER IS DECIDED FROM are one
	// row, so any node reads both as the last wrote them, on the store's clock.
	job := mustLaunched(t, s, run("t1"))
	wrote, ok, err := s.StepHold(t.Context(), "t1", job, keepOpen)
	if err != nil || !ok {
		t.Fatalf("StepHold = %v, %v; want it written", ok, err)
	}
	row := mustGet(t, s, "t1").JobHold()
	if len(row.HeldFor) != 1 || row.HeldFor[0] != heldReport().Work[0] || row.HoldBy != sandbox.HeldByAgent ||
		row.HeldSince.IsZero() || row.NextCheckAt.Since(row.HeldSince) != time.Hour || !row.HeldSince.Equal(wrote.HeldSince) {
		t.Errorf("the row shows %+v, want the sub-agent, by the agent's choice, checked an hour on", row)
	}
	var given sandbox.RunHold
	if _, _, err := s.StepHold(t.Context(), "t1", job, func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
		given = h
		return h
	}); err != nil || given.Choice != sandbox.HoldKeepOpen || !given.Covered || !given.Since.Equal(wrote.Since) {
		t.Errorf("the next step is given %+v (%v), want the choice and its interval", given, err)
	}
}

func testAStepThatChangesNothingWritesNothing(t *testing.T, s sandbox.PendingStore) {
	// A REST ANSWERED OFF THE ROW leaves the row as it was: a run never held
	// keeps no hold, so a later turn's work is judged afresh.
	//
	// Mutation: write the hold the step returned unchanged.
	job := mustLaunched(t, s, run("t1"))
	if _, ok, err := s.StepHold(t.Context(), "t1", job, func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
		return h
	}); !ok || err != nil {
		t.Fatalf("StepHold = %v, %v; want the running job answered", ok, err)
	}
	if row := mustGet(t, s, "t1"); row.Hold != nil {
		t.Errorf("a step that changed nothing left the row holding %+v, want no hold", *row.Hold)
	}
}

func testOnlyTheRunningJobsHoldMoves(t *testing.T, s sandbox.PendingStore) {
	// A BOX OUTLIVING ITS JOB holds nothing open: its word is refused, and the
	// job running now is asked for its own.
	job := mustLaunched(t, s, run("t1"))
	for _, launch := range []string{"", "another-job"} {
		if _, ok, err := s.StepHold(t.Context(), "t1", launch, keepOpen); ok || err != nil {
			t.Errorf("a hold of job %q = %v, %v; want it refused", launch, ok, err)
		}
	}
	if _, ok, err := s.StepHold(t.Context(), "no-such-run", job, keepOpen); ok || err != nil {
		t.Errorf("a hold of no run = %v, %v; want it refused", ok, err)
	}
	if h := mustGet(t, s, "t1").Hold; h != nil {
		t.Errorf("a refused hold wrote %+v", *h)
	}
}

func testTheNextJobOpensWithNoHold(t *testing.T, s sandbox.PendingStore) {
	// A CHOICE IS THE JOB'S THAT MADE IT: carried to the next, "keep it open"
	// would cover work that job never named.
	first := mustLaunched(t, s, run("t1"))
	if _, ok, err := s.StepHold(t.Context(), "t1", first, keepOpen); !ok || err != nil {
		t.Fatalf("StepHold = %v, %v; want it written", ok, err)
	}
	second := mustBeginLaunch(t, s, run("t1"))
	if h := mustGet(t, s, "t1").JobHold(); h.Choice != "" || len(h.HeldFor) != 0 {
		t.Errorf("the next job opens held as %+v", h)
	}
	var given sandbox.RunHold
	if _, ok, err := s.StepHold(t.Context(), "t1", second, func(h sandbox.RunHold, _ coord.StoreNow[coord.InRuns]) sandbox.RunHold {
		given = h
		return h
	}); !ok || err != nil || given.Choice != "" || given.Said != 0 {
		t.Errorf("the next job's first step is given %+v (%v, %v), want none", given, ok, err)
	}
}

func testAQuestionIsItsJobsAlone(t *testing.T, s sandbox.PendingStore) {
	// THE JOB THAT ASKED A PERSON (ADR-0213): with work it keeps running, it holds
	// on, its choice kept and its question to be put at once; with nothing left
	// running, it is told to end for the question, which parks the run. The job
	// a later launch starts carries neither the question nor the choice, and
	// holds its run open as any other does.
	first := mustLaunched(t, s, run("t1"))
	Ask(t, s, "t1", Question("which branch?", sandbox.AskToRequester))
	if h, ok, err := s.StepHold(t.Context(), "t1", first, keepOpen); !ok || err != nil || !h.Asked() ||
		h.Choice != sandbox.HoldKeepOpen || h.Ended != "" || !h.ToPut() {
		t.Errorf("the job that asked, its work running, is held as %+v (%v, %v), want it held on with its "+
			"question to put", h, ok, err)
	}
	rests := func(h sandbox.RunHold, now coord.StoreNow[coord.InRuns]) sandbox.RunHold {
		h, _ = h.Next(sandbox.HoldReport{RequestsLeft: -1}, time.Hour, now)
		return h
	}
	if h, ok, err := s.StepHold(t.Context(), "t1", first, rests); !ok || err != nil || h.Ended != sandbox.WhyAsked {
		t.Errorf("the job that asked, nothing running, is held as %+v (%v, %v), want it told to end for its "+
			"question", h, ok, err)
	}
	second := mustBeginLaunch(t, s, run("t1"))
	if h, ok, err := s.StepHold(t.Context(), "t1", second, keepOpen); !ok || err != nil || h.Asked() ||
		h.Choice != sandbox.HoldKeepOpen || len(h.HeldFor) != 1 {
		t.Errorf("the next job is held as %+v (%v, %v), want its own choice kept", h, ok, err)
	}
}
